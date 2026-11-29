package vault

import (
	"context"
	"crypto/sha256"
	"maps"

	"goodkind.io/configsctl/internal/redact"
)

// Snapshot contains one command's resolved values and manifest identity.
type Snapshot struct {
	manifest       Manifest
	values         map[string]string
	authentication [sha256.Size]byte
	token          string
}

type snapshotKey struct{}

// LoadSnapshot resolves the complete manifest with one SDK batch.
//
// Reuse requires matching manifest content and authentication.
//
// Example:
//
//	LoadSnapshot(ctx, File, token)
func LoadSnapshot(ctx context.Context, path, token string) (*Snapshot, error) {
	store, err := Open(ctx, path, token)
	if err != nil {
		return nil, err
	}

	return store.Snapshot(ctx, token)
}

// Snapshot resolves this store once for reuse during a command.
//
// The returned values remain private and independent of later store changes.
//
// Example:
//
//	store.Snapshot(ctx, token)
func (s *Store) Snapshot(ctx context.Context, token string) (*Snapshot, error) {
	values, err := s.Values(ctx)
	if err != nil {
		return nil, err
	}

	manifest := Manifest{Version: s.manifest.Version, Secrets: maps.Clone(s.manifest.Secrets)}

	return &Snapshot{
		manifest:       manifest,
		values:         values,
		authentication: sha256.Sum256([]byte(token)),
		token:          token,
	}, nil
}

// WithSnapshot shares resolved values only within the returned command context.
//
// Value readers revalidate the manifest before using the snapshot.
//
// Example:
//
//	ctx = WithSnapshot(ctx, snapshot)
func WithSnapshot(ctx context.Context, snapshot *Snapshot) context.Context {
	return context.WithValue(ctx, snapshotKey{}, snapshot)
}

// Patterns includes every resolved value and the service account token.
//
// Empty values do not create redaction patterns.
//
// Example:
//
//	patterns := snapshot.Patterns()
func (s *Snapshot) Patterns() []redact.Pattern {
	patterns := []redact.Pattern{{Value: []byte(s.token), Label: ServiceAccountEnvironment}}
	for _, key := range sortedKeys(s.values) {
		if s.values[key] != "" {
			patterns = append(patterns, redact.Pattern{Value: []byte(s.values[key]), Label: key})
		}
	}

	return patterns
}

func snapshotValues(ctx context.Context, path, token string) (map[string]string, bool, error) {
	snapshot, exists := ctx.Value(snapshotKey{}).(*Snapshot)
	if !exists || snapshot == nil {
		return nil, false, nil
	}

	manifest, err := ReadManifest(path)
	if err != nil {
		return nil, false, err
	}

	if snapshot.authentication != sha256.Sum256([]byte(token)) ||
		manifest.Version != snapshot.manifest.Version ||
		!maps.Equal(manifest.Secrets, snapshot.manifest.Secrets) {
		return nil, false, nil
	}

	return maps.Clone(snapshot.values), true, nil
}
