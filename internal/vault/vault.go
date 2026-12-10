// Package vault resolves secret manifest references with the 1Password SDK.
package vault

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"sort"
	"strings"

	onepassword "github.com/1password/onepassword-sdk-go"
)

// ServiceAccountEnvironment selects the SDK authentication variable.
const ServiceAccountEnvironment = "OP_SERVICE_ACCOUNT_TOKEN"

const fingerprintHexLength = 8

// Backend defines the SDK operations used by the secret store.
type Backend interface {
	Resolve(ctx context.Context, reference string) (string, error)
	ResolveAll(ctx context.Context, references []string) (onepassword.ResolveAllResponse, error)
	Get(ctx context.Context, vaultID, itemID string) (onepassword.Item, error)
	Put(ctx context.Context, item onepassword.Item) (onepassword.Item, error)
}

// Store binds a validated manifest to an authenticated SDK client.
type Store struct {
	manifest Manifest
	path     string
	backend  Backend
}

// Token reads the required service account token from the process environment.
func Token() (string, error) {
	token := os.Getenv(ServiceAccountEnvironment)
	if strings.TrimSpace(token) == "" {
		return "", errTokenRequired
	}

	return token, nil
}

// Open authenticates with 1Password without desktop authorization.
func Open(ctx context.Context, path, token string) (*Store, error) {
	manifest, err := ReadManifest(path)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(token) == "" {
		return nil, errTokenRequired
	}

	backend, err := newBackend(ctx, token)
	if err != nil {
		return nil, errAuthentication
	}

	return NewStore(path, manifest, backend)
}

// NewStore validates a manifest and accepts the SDK operation boundary.
func NewStore(path string, manifest Manifest, backend Backend) (*Store, error) {
	if err := manifest.Validate(); err != nil {
		return nil, err
	}

	if backend == nil {
		return nil, errBackendRequired
	}

	return &Store{manifest: manifest, path: path, backend: backend}, nil
}

// Keys returns sorted logical secret keys.
func Keys(path, token string) ([]string, error) {
	manifest, err := ReadManifest(path)
	if err != nil {
		return nil, err
	}

	return sortedKeys(manifest.Secrets), nil
}

// KeyDetail reports a key name, byte length, and token-keyed fingerprint.
type KeyDetail struct {
	Name        string
	Length      int
	Fingerprint string
}

// KeyDetails computes fingerprints keyed by the current service account token.
// Comparisons require the same token.
func KeyDetails(path, token string) ([]KeyDetail, error) {
	values, err := Values(path, token)
	if err != nil {
		return nil, err
	}

	details := make([]KeyDetail, 0, len(values))
	for _, key := range sortedKeys(values) {
		mac := hmac.New(sha256.New, []byte(token))
		mac.Write([]byte(values[key]))
		details = append(
			details,
			KeyDetail{
				Name:        key,
				Length:      len(values[key]),
				Fingerprint: hex.EncodeToString(mac.Sum(nil))[:fingerprintHexLength],
			},
		)
	}

	return details, nil
}

// Secret resolves one logical manifest key.
func Secret(key, path, token string) (string, error) {
	return SecretContext(context.Background(), key, path, token)
}

// SecretContext resolves a key within the caller's cancellation context.
func SecretContext(ctx context.Context, key, path, token string) (string, error) {
	values, reused, err := snapshotValues(ctx, path, token)
	if err != nil {
		return "", err
	}

	if reused {
		value, exists := values[key]
		if !exists {
			return "", secretError(key, errMissingKey)
		}

		return value, nil
	}

	store, err := Open(ctx, path, token)
	if err != nil {
		return "", err
	}

	return store.Secret(ctx, key)
}

// Secret resolves one referenced field without exposing SDK diagnostic bodies.
func (s *Store) Secret(ctx context.Context, key string) (string, error) {
	entry, ok := s.manifest.Secrets[key]
	if !ok {
		return "", secretError(key, errMissingKey)
	}

	value, err := s.backend.Resolve(ctx, entry.Reference)
	if err != nil {
		return "", secretError(key, errResolve)
	}

	return value, nil
}

// Values resolves every manifest reference for process redaction.
func Values(path, token string) (map[string]string, error) {
	return ValuesContext(context.Background(), path, token)
}

// ValuesContext resolves the manifest within the caller's cancellation context.
func ValuesContext(ctx context.Context, path, token string) (map[string]string, error) {
	values, reused, err := snapshotValues(ctx, path, token)
	if err != nil {
		return nil, err
	}

	if reused {
		return values, nil
	}

	store, err := Open(ctx, path, token)
	if err != nil {
		return nil, err
	}

	return store.Values(ctx)
}

// Values resolves all logical keys and stops if any reference fails.
//
// One SDK batch resolves the complete manifest. Each response must match the
// referenced vault and item before the method returns any values.
//
// Example:
//
//	values, err := store.Values(ctx)
//	if err != nil {
//		return err
//	}
//	fmt.Println(len(values))
func (s *Store) Values(ctx context.Context) (map[string]string, error) {
	values := make(map[string]string, len(s.manifest.Secrets))
	if len(s.manifest.Secrets) == 0 {
		return values, nil
	}

	keys := sortedKeys(s.manifest.Secrets)

	references := make([]string, 0, len(keys))
	for _, key := range keys {
		references = append(references, s.manifest.Secrets[key].Reference)
	}

	resolved, err := s.backend.ResolveAll(ctx, references)
	if err != nil {
		return nil, errResolve
	}

	for _, key := range keys {
		reference := s.manifest.Secrets[key].Reference
		result, exists := resolved.IndividualResponses[reference]
		parts := referenceParts(reference)
		if !exists || result.Error != nil || result.Content == nil ||
			result.Content.VaultID != parts[0] ||
			result.Content.ItemID != parts[1] {
			return nil, secretError(key, errResolve)
		}

		values[key] = result.Content.Secret
	}

	return values, nil
}

func sortedKeys[T interface{ string | Entry | []string }](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	return keys
}
