package vault

import (
	"errors"
	"fmt"
	"log/slog"
)

var (
	errReference    = errors.New("use vault ID, item ID, and field ID in the op:// reference")
	errScope        = errors.New("host, environment, and concern scope metadata are required")
	errAlias        = errors.New("each remote field must have one manifest key")
	errMissingKey   = errors.New("secret key does not exist")
	errExistingKey  = errors.New("secret key already exists")
	errDuplicateKey = errors.New("secret key occurs more than once")
	errMissingField = errors.New("referenced field does not exist")
	errResolve      = errors.New("check the 1Password reference and service account access")
	errReadItem     = errors.New(
		"read 1Password item: check references and service account access",
	)
	errWriteItem     = errors.New("1Password item update failed")
	errTokenRequired = errors.New(
		"set OP_SERVICE_ACCOUNT_TOKEN to a 1Password service account token",
	)
	errAuthentication = errors.New(
		"authenticate with 1Password: check OP_SERVICE_ACCOUNT_TOKEN and account access",
	)
	errBackendRequired  = errors.New("a 1Password backend is required")
	errMappingRequired  = errors.New("stdin must contain a YAML mapping of secret keys to strings")
	errManifestVersion  = errors.New("secrets.json requires version 1")
	errManifestSecrets  = errors.New("secrets.json requires a secrets mapping")
	errManifestKey      = errors.New("secrets.json contains an invalid secret key")
	errManifestJSON     = errors.New("secret manifest must contain valid version 1 JSON")
	errManifestTrailing = errors.New("secret manifest must contain one JSON document")
	errManifestEncode   = errors.New("encode secret manifest")
)

func secretError(key string, cause error) error {
	slog.Error("secrets.operation.failed", "key", key, "err", cause)

	return fmt.Errorf("secret %q: %w", key, cause)
}
