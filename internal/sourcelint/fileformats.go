// Terraform can load a service configuration from its own file. Keeping
// authored YAML in a YAML template lets readers see its structure directly.
//
//	manifest = templatefile("${path.module}/files/api.yaml.tftpl", {
//	  port = var.port
//	})
//
// Terraform can still encode a Kubernetes Secret from runtime inputs.

package sourcelint

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"go.yaml.in/yaml/v3"
)

const (
	templateSuffix = ".tftpl"
	purposeMessage = "Add an opening comment that explains where this file fits"
	wordingMessage = "Rewrite this comment with a specific subject and omit the word “the”"
)

var commentedFormats = []string{
	".yaml",
	".yml",
	".conf",
	".server",
	".sh",
	".ldif",
	".ini",
	".toml",
	".sql",
	".service",
	".timer",
	".socket",
	".mount",
}

var (
	commentArticle = regexp.MustCompile(`(?i)\bthe[ \t]+[a-z]`)
	blockConfig    = regexp.MustCompile(
		`(?m)^\s*(?:(?:http|events|server|stream)\b[^\n{}]*|[a-zA-Z0-9.-]+:[0-9]+)\s*\{\s*$`,
	)
	imageSetting = regexp.MustCompile(`^\s*image:\s*["']?([^\s"'#]+)`)
)

func hygieneHCL(filename string) bool {
	return strings.HasSuffix(filename, ".tf") || strings.HasSuffix(filename, ".tofu")
}

func hygieneFormat(filename string) string {
	return path.Ext(strings.TrimSuffix(filename, templateSuffix))
}

func hygieneSource(filename string) bool {
	if hygieneHCL(filename) || strings.HasSuffix(filename, ".tf.json") ||
		strings.HasSuffix(filename, ".tofu.json") {
		return true
	}

	return slices.Contains(commentedFormats, hygieneFormat(filename))
}

func literalString(expression hclsyntax.Expression) string {
	if expression == nil || len(expression.Variables()) != 0 {
		return ""
	}

	value, diagnostics := expression.Value(nil)
	if diagnostics.HasErrors() || value.IsNull() || !value.IsKnown() || value.Type() != cty.String {
		return ""
	}

	return value.AsString()
}

func (scan *hygieneScan) checkComments(filename string, text []byte, hclSource bool) {
	format := hygieneFormat(filename)
	if format == ".json" {
		return
	}

	comments := make(map[int]string)
	if hclSource {
		tokens, _ := hclsyntax.LexConfig(text, filename, hcl.InitialPos)
		for _, token := range tokens {
			if token.Type == hclsyntax.TokenComment {
				comments[token.Range.Start.Line] = string(token.Bytes)
			}
		}
	} else {
		for lineIndex, line := range strings.Split(string(text), "\n") {
			trimmed := strings.TrimSpace(line)
			if assetComment(format, trimmed) {
				comments[lineIndex+1] = trimmed
			}
		}
	}

	// A shell interpreter line or cloud-init marker can precede a purpose
	// comment. Neither explains what a file configures.
	location := hcl.Range{Filename: filename, Start: hcl.InitialPos, End: hcl.InitialPos}

	for lineIndex, line := range strings.Split(string(text), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" ||
			lineIndex == 0 && (strings.HasPrefix(trimmed, "#!") || trimmed == "#cloud-config") {
			continue
		}

		comment, found := comments[lineIndex+1]
		first, _, _ := strings.Cut(strings.TrimSpace(comment), "\n")
		if !found || !strings.HasPrefix(trimmed, first) ||
			strings.Trim(comment, " \t\r\n#/*;-") == "" {
			location.Start.Line = lineIndex + 1
			scan.add(location, hygieneComment, "", purposeMessage, true)
		}

		break
	}

	for line, comment := range comments {
		if commentArticle.MatchString(comment) {
			location.Start.Line = line
			location.Start.Byte = line
			identity := fmt.Sprintf(
				"%x",
				sha256.Sum256([]byte(strings.Join(strings.Fields(comment), " "))),
			)
			scan.add(location, hygieneWording, identity, wordingMessage, true)
		}
	}
}

var semicolonFormats = []string{".ini", ".service", ".timer", ".socket", ".mount"}

func assetComment(format, line string) bool {
	return strings.HasPrefix(line, "#") ||
		format == ".sql" && strings.HasPrefix(line, "--") ||
		slices.Contains(semicolonFormats, format) && strings.HasPrefix(line, ";")
}

func commandField(name string) bool {
	return name == scriptAttribute || name == commandAttribute
}

func embeddedFormat(command bool, value string) bool {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "#!") || blockConfig.MatchString(trimmed) {
		return true
	}

	if command && strings.HasPrefix(trimmed, "exec ") {
		return true
	}

	if !strings.Contains(trimmed, "\n") {
		return false
	}

	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return json.Valid([]byte(trimmed))
	}

	var document map[string]yaml.Node

	return yaml.Unmarshal([]byte(trimmed), &document) == nil && document["apiVersion"].Kind != 0 &&
		document["kind"].Kind != 0
}

func literalManifest(expression hclsyntax.Expression) bool {
	object, ok := expression.(*hclsyntax.ObjectConsExpr)
	if !ok {
		return false
	}

	var version, kind string

	for _, item := range object.Items {
		key := literalString(item.KeyExpr)
		if key == "apiVersion" {
			version = literalString(item.ValueExpr)
		}

		if key == "kind" {
			kind = literalString(item.ValueExpr)
		}
	}

	return version != "" && kind != "" && (kind != "Secret" || len(expression.Variables()) == 0)
}
