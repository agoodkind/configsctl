// Package tofufiles selects the OpenTofu source files that a module evaluates.
package tofufiles

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
)

// Blocks reads matching blocks from the active files in an OpenTofu module.
// It parses native and JSON configuration with the same precedence as Discover.
func Blocks(dir string, schema *hcl.BodySchema) (hcl.Blocks, error) {
	native, jsonFiles, err := Discover(dir)
	if err != nil {
		return nil, err
	}

	parser := hclparse.NewParser()
	var blocks hcl.Blocks

	for index, path := range append(native, jsonFiles...) {
		parse := parser.ParseHCLFile
		if index >= len(native) {
			parse = parser.ParseJSONFile
		}

		file, diags := parse(path)
		if diags.HasErrors() {
			slog.Error("tofu module parse failed", "path", path, "err", diags.Error())
			return nil, fmt.Errorf("parse %s: %w", path, diags)
		}

		content, _, diags := file.Body.PartialContent(schema)
		if diags.HasErrors() {
			slog.Error("tofu block read failed", "path", path, "err", diags.Error())
			return nil, fmt.Errorf("read blocks in %s: %w", path, diags)
		}

		blocks = append(blocks, content.Blocks...)
	}

	return blocks, nil
}

// Discover returns active native and JSON source files in directory order.
// A .tofu file replaces the matching .tf file with the same encoding.
func Discover(directory string) (native, jsonFiles []string, err error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		slog.Error("tofu.source.discovery_failed", "directory", directory, "err", err)
		return nil, nil, fmt.Errorf("read OpenTofu source directory %s: %w", directory, err)
	}

	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names[entry.Name()] = true
		}
	}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !Active(name, names) {
			continue
		}

		path := filepath.Join(directory, name)
		if strings.HasSuffix(name, ".json") {
			jsonFiles = append(jsonFiles, path)
		} else {
			native = append(native, path)
		}
	}

	return native, jsonFiles, nil
}

// Active reports whether OpenTofu loads name among the files in one directory.
func Active(name string, names map[string]bool) bool {
	return !ignored(name) && sourceFile(name) && !replaced(name, names)
}

func ignored(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~") ||
		(strings.HasPrefix(name, "#") && strings.HasSuffix(name, "#"))
}

func sourceFile(name string) bool {
	return strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json") ||
		strings.HasSuffix(name, ".tofu") || strings.HasSuffix(name, ".tofu.json")
}

func replaced(name string, names map[string]bool) bool {
	if stem, matched := strings.CutSuffix(name, ".tf"); matched {
		return names[stem+".tofu"]
	}

	if stem, matched := strings.CutSuffix(name, ".tf.json"); matched {
		return names[stem+".tofu.json"]
	}

	return false
}
