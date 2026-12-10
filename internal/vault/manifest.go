package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Scope classifies a secret. The service account determines access permissions.
type Scope struct {
	Host        string `json:"host"`
	Environment string `json:"environment"`
	Concern     string `json:"concern"`
}

// Entry identifies a remote field and its descriptive scope.
type Entry struct {
	Reference string `json:"reference"`
	Scope     Scope  `json:"scope"`
}

// Manifest maps logical secret keys to 1Password references.
type Manifest struct {
	Version int              `json:"version"`
	Secrets map[string]Entry `json:"secrets"`
}

var (
	referencePattern = regexp.MustCompile(`^op://[a-z2-7]{26}/[a-z2-7]{26}/[A-Za-z0-9_-]+$`)
	keyPattern       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Validate checks the manifest contract.
//
// Each key requires scope metadata and a unique immutable field reference.
//
// Example:
//
//	if err := manifest.Validate(); err != nil {
//		return err
//	}
func (m Manifest) Validate() error {
	if m.Version != 1 {
		return errManifestVersion
	}

	if m.Secrets == nil {
		return errManifestSecrets
	}

	seen := make(map[string]string, len(m.Secrets))
	for _, key := range sortedKeys(m.Secrets) {
		entry := m.Secrets[key]
		if !keyPattern.MatchString(key) {
			return errManifestKey
		}

		if !referencePattern.MatchString(entry.Reference) {
			return secretError(key, errReference)
		}

		if strings.TrimSpace(entry.Scope.Host) == "" ||
			strings.TrimSpace(entry.Scope.Environment) == "" ||
			strings.TrimSpace(entry.Scope.Concern) == "" {
			return secretError(key, errScope)
		}

		if previous, ok := seen[entry.Reference]; ok {
			return secretError(previous+", "+key, errAlias)
		}

		seen[entry.Reference] = key
	}

	return nil
}

// ReadManifest decodes and validates a nonsecret JSON manifest.
//
// Unknown fields and unsupported reference formats fail validation.
//
// Example:
//
//	manifest, err := ReadManifest(File)
//	if err != nil {
//		return err
//	}
//	fmt.Println(manifest.Version) // 1
func ReadManifest(path string) (Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		slog.Error("secrets.manifest.read_failed", "path", path, "err", err)

		return Manifest{}, fmt.Errorf("read secret manifest: %w", err)
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var manifest Manifest
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, errManifestJSON
	}

	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return Manifest{}, errManifestTrailing
	}

	if err := manifest.Validate(); err != nil {
		return Manifest{}, err
	}

	return manifest, nil
}

func writeManifest(path string, manifest Manifest) error {
	if err := manifest.Validate(); err != nil {
		return err
	}

	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return errManifestEncode
	}

	file, err := os.CreateTemp(filepath.Dir(path), ".secrets-*.json")
	if err != nil {
		slog.Error("secrets.manifest.create_failed", "path", path, "err", err)

		return fmt.Errorf("create secret manifest: %w", err)
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(append(data, '\n')); err != nil {
		file.Close()
		slog.Error("secrets.manifest.write_failed", "path", path, "err", err)

		return fmt.Errorf("write secret manifest: %w", err)
	}

	if err := file.Close(); err != nil {
		slog.Error("secrets.manifest.close_failed", "path", path, "err", err)

		return fmt.Errorf("close secret manifest: %w", err)
	}

	if err := os.Rename(file.Name(), path); err != nil {
		slog.Error("secrets.manifest.replace_failed", "path", path, "err", err)

		return fmt.Errorf("replace secret manifest: %w", err)
	}

	return nil
}
