package providerreleases

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"golang.org/x/mod/sumdb/dirhash"
	"goodkind.io/configsctl/internal/procgroup"
)

const (
	providerLockName = ".terraform.lock.hcl"
	providerSeedName = ".terraform.providers.hcl"
	providerBlock    = "provider"
)

var (
	errProviderLockType      = errors.New("provider lock must be a regular file")
	errProviderLockMigration = errors.New(
		"move third-party entries to .terraform.providers.hcl, " +
			"remove the tracked .terraform.lock.hcl, and add .terraform.lock.hcl to .gitignore",
	)
)

type providerLockFile struct {
	data   []byte
	exists bool
}

func readProviderLock(path string) (providerLockFile, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return providerLockFile{data: nil, exists: false}, nil
	}

	if err == nil && !info.Mode().IsRegular() {
		return providerLockFile{}, fmt.Errorf("%s: %w", path, errProviderLockType)
	}

	if err != nil {
		slog.Error("providers.lock_inspect_failed", "path", path, "err", err)

		return providerLockFile{}, fmt.Errorf("inspect provider lock %s: %w", path, err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		slog.Error("providers.lock_read_failed", "path", path, "err", err)

		return providerLockFile{}, fmt.Errorf("read provider lock %s: %w", path, err)
	}

	return providerLockFile{data: data, exists: true}, nil
}

func requireWritableProviderLock(
	ctx context.Context,
	workspace string,
	installed bool,
	current providerLockFile,
) error {
	if installed {
		if current.exists {
			return fmt.Errorf(
				"the installed artifact includes .terraform.lock.hcl: %w before reinstalling",
				errProviderLockMigration,
			)
		}

		return nil
	}

	command := exec.CommandContext(ctx, "git", "ls-files", "-z", "--", providerLockName)
	command.Dir = workspace
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = os.Stderr
	if err := procgroup.Run(command); err != nil {
		slog.Error("providers.git_lock_inspect_failed", "workspace", workspace, "err", err)

		return fmt.Errorf("verify .terraform.lock.hcl is untracked: %w", err)
	}

	if output.Len() != 0 {
		return fmt.Errorf(
			"the Git index includes .terraform.lock.hcl: %w",
			errProviderLockMigration,
		)
	}

	return nil
}

func providerLockDocument(data []byte) (*hclwrite.File, error) {
	file, diagnostics := hclwrite.ParseConfig(data, providerLockName, hcl.InitialPos)
	if diagnostics.HasErrors() {
		slog.Error("providers.lock_parse_failed", "err", diagnostics.Error())

		return nil, fmt.Errorf("parse %s: %w", providerLockName, diagnostics)
	}

	return file, nil
}

func seedProviderLock(
	seed providerLockFile,
	runtime providerLockFile,
	releases map[string]string,
	rows []pinRow,
	mirror string,
) ([]byte, error) {
	file, err := mergeProviderLocks(seed, runtime)
	if err != nil {
		return nil, err
	}

	body := file.Body()
	for _, block := range body.Blocks() {
		labels := block.Labels()
		if block.Type() == providerBlock && len(labels) == 1 {
			if _, dynamic := releases[canonicalProviderSource(labels[0])]; dynamic {
				body.RemoveBlock(block)
			}
		}
	}

	for _, row := range rows {
		hash, err := mirrorProviderHash(mirror, row)
		if err != nil {
			return nil, err
		}

		body.AppendNewline()
		block := body.AppendNewBlock(providerBlock, []string{row.source}).Body()
		block.SetAttributeValue("version", cty.StringVal(row.version))
		block.SetAttributeValue("hashes", cty.ListVal([]cty.Value{cty.StringVal(hash)}))
	}

	return file.Bytes(), nil
}

func mergeProviderLocks(seed, runtime providerLockFile) (*hclwrite.File, error) {
	current, err := providerLockDocument(runtime.data)
	if err != nil || !seed.exists {
		return current, err
	}

	base, err := providerLockDocument(seed.data)
	if err != nil {
		return nil, err
	}

	seeded := make(map[string]bool)

	for _, block := range base.Body().Blocks() {
		if source := providerLockSource(block); source != "" {
			seeded[source] = true
		}
	}

	for _, block := range current.Body().Blocks() {
		if source := providerLockSource(block); source != "" && !seeded[source] {
			base.Body().AppendNewline()
			base.Body().AppendBlock(block)
		}
	}

	return base, nil
}

func providerLockSource(block *hclwrite.Block) string {
	labels := block.Labels()
	if block.Type() != providerBlock || len(labels) != 1 {
		return ""
	}

	return canonicalProviderSource(labels[0])
}

func sameProviderSelections(current, candidate []byte) (bool, error) {
	first, err := providerLockDocument(current)
	if err != nil {
		return false, err
	}

	second, err := providerLockDocument(candidate)
	if err != nil {
		return false, err
	}

	return maps.Equal(providerLockSelections(first), providerLockSelections(second)), nil
}

func providerLockSelections(file *hclwrite.File) map[string]string {
	selections := make(map[string]string)

	for _, block := range file.Body().Blocks() {
		var tokens hclwrite.Tokens

		for _, name := range []string{"version", "hashes"} {
			if attribute := block.Body().GetAttribute(name); attribute != nil {
				tokens = attribute.Expr().BuildTokens(tokens)
			}
		}

		var selection strings.Builder

		for _, token := range tokens {
			if token.Type == hclsyntax.TokenComma || token.Type == hclsyntax.TokenNewline ||
				token.Type == hclsyntax.TokenComment {
				continue
			}

			selection.Write(token.Bytes)
		}

		selections[providerLockSource(block)] = selection.String()
	}

	return selections
}

func mirrorProviderHash(mirror string, row pinRow) (string, error) {
	directory := filepath.Join(mirror, filepath.FromSlash(row.source), row.version, row.platform)
	hash, err := dirhash.HashDir(directory, "", dirhash.Hash1)
	if err != nil {
		slog.Error(
			"providers.mirror_hash_failed",
			"source",
			row.source,
			"version",
			row.version,
			"err",
			err,
		)

		return "", fmt.Errorf("hash the installed provider %s %s: %w", row.source, row.version, err)
	}

	return hash, nil
}

func writeProviderFile(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".configsctl-provider-*")
	if err != nil {
		slog.Error("providers.file_create_failed", "path", path, "err", err)

		return fmt.Errorf("create a temporary provider file for %s: %w", path, err)
	}

	defer func() { _ = os.Remove(file.Name()) }()
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		slog.Error("providers.file_write_failed", "path", path, "err", err)

		return fmt.Errorf("write a temporary provider file for %s: %w", path, err)
	}

	if err := os.Rename(file.Name(), path); err != nil {
		slog.Error("providers.file_publish_failed", "path", path, "err", err)

		return fmt.Errorf("publish provider file %s: %w", path, err)
	}

	return nil
}

func restoreProviderFile(path string, original providerLockFile, runErr error) error {
	if original.exists {
		return errors.Join(runErr, writeProviderFile(path, original.data))
	}

	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Error("providers.lock_recovery_failed", "path", path, "err", err)

		return errors.Join(
			runErr,
			fmt.Errorf("remove the incomplete provider lock %s: %w", path, err),
		)
	}

	return runErr
}

func providerInstallationEnvironment(environment []string, configuration string) []string {
	if configuration == "" {
		return environment
	}

	const prefix = providerConfigVariable + "="

	result := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if !strings.HasPrefix(entry, prefix) {
			result = append(result, entry)
		}
	}

	return append(result, prefix+configuration)
}
