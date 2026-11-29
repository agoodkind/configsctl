package providerreleases

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"golang.org/x/mod/sumdb/dirhash"
	"goodkind.io/configsctl/internal/procgroup"
)

const (
	providerLockName = ".terraform.lock.hcl"
	providerSeedName = ".terraform.providers.hcl"
)

type providerLockFile struct {
	data   []byte
	exists bool
}

func readProviderLock(path string) (providerLockFile, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return providerLockFile{}, nil
	}

	if err == nil && !info.Mode().IsRegular() {
		return providerLockFile{}, fmt.Errorf("provider lock %s must be a regular file", path)
	}

	if err != nil {
		return providerLockFile{}, fmt.Errorf("inspect provider lock %s: %w", path, err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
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
	migration := "move third-party entries to .terraform.providers.hcl, remove the tracked .terraform.lock.hcl, and add .terraform.lock.hcl to .gitignore"
	if installed {
		if current.exists {
			return fmt.Errorf(
				"the installed source includes .terraform.lock.hcl; %s before installing the artifact",
				migration,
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
		return fmt.Errorf("verify .terraform.lock.hcl is untracked: %w", err)
	}

	if output.Len() != 0 {
		return fmt.Errorf("Git tracks .terraform.lock.hcl; %s", migration)
	}

	return nil
}

func providerLockDocument(data []byte) (*hclwrite.File, error) {
	file, diagnostics := hclwrite.ParseConfig(data, providerLockName, hcl.InitialPos)
	if diagnostics.HasErrors() {
		return nil, fmt.Errorf("parse %s: %w", providerLockName, diagnostics)
	}

	return file, nil
}

func seedProviderLock(
	base []byte,
	releases map[string]string,
	rows []pinRow,
	mirror string,
) ([]byte, error) {
	file, err := providerLockDocument(base)
	if err != nil {
		return nil, err
	}

	body := file.Body()
	for _, block := range body.Blocks() {
		labels := block.Labels()
		if block.Type() == "provider" && len(labels) == 1 {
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
		block := body.AppendNewBlock("provider", []string{row.source}).Body()
		block.SetAttributeValue("version", cty.StringVal(row.version))
		block.SetAttributeValue("hashes", cty.ListVal([]cty.Value{cty.StringVal(hash)}))
	}

	return file.Bytes(), nil
}

func mirrorProviderHash(mirror string, row pinRow) (string, error) {
	directory := filepath.Join(mirror, filepath.FromSlash(row.source), row.version, row.platform)
	hash, err := dirhash.HashDir(directory, "", dirhash.Hash1)
	if err != nil {
		return "", fmt.Errorf("hash the installed provider %s %s: %w", row.source, row.version, err)
	}

	return hash, nil
}

func writeProviderFile(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".configsctl-provider-*")
	if err != nil {
		return fmt.Errorf("create a temporary provider file for %s: %w", path, err)
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("write a temporary provider file for %s: %w", path, err)
	}

	if err := os.Rename(file.Name(), path); err != nil {
		return fmt.Errorf("publish provider file %s: %w", path, err)
	}

	return nil
}

func restoreProviderFile(path string, original providerLockFile, runErr error) error {
	if original.exists {
		return errors.Join(runErr, writeProviderFile(path, original.data))
	}

	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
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
