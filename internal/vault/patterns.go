package vault

import (
	"fmt"
	"log/slog"
	"path/filepath"

	"goodkind.io/configsctl/internal/redact"
)

// File is the secret manifest path relative to the repository root.
const File = "secrets.json"

// Patterns resolves manifest references and includes the authentication token.
func Patterns(root, token string) ([]redact.Pattern, error) {
	vaultPath := filepath.Join(root, File)
	values, err := Values(vaultPath, token)
	if err != nil {
		slog.Error("vault patterns load failed", "vault", vaultPath, "err", err)
		return nil, fmt.Errorf("load vault values from %s: %w", vaultPath, err)
	}

	patterns := []redact.Pattern{{Value: []byte(token), Label: ServiceAccountEnvironment}}

	for name, value := range values {
		if value != "" {
			patterns = append(patterns, redact.Pattern{Value: []byte(value), Label: name})
		}
	}

	return patterns, nil
}
