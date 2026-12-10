package vault

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"

	"goodkind.io/configsctl/internal/redact"
)

// Snapshot contains one command's resolved values and manifest identity.
type Snapshot struct {
	manifest       Manifest
	values         map[string]string
	authentication [sha256.Size]byte
	token          string
}

type (
	snapshotKey  struct{}
	snapshotsKey struct{}
)

var errSnapshotChanged = errors.New("secret manifest or authentication changed; rerun the command")

// LoadSnapshot resolves the complete manifest with one SDK batch.
//
// Reuse requires matching manifest content and authentication.
//
// Example:
//
//	snapshot, err := LoadSnapshot(ctx, File, token)
//	if err != nil {
//		return err
//	}
//	fmt.Println(snapshot != nil) // true
func LoadSnapshot(ctx context.Context, path, token string) (*Snapshot, error) {
	store, err := Open(ctx, path, token)
	if err != nil {
		return nil, err
	}

	return store.Snapshot(ctx, token)
}

// Snapshot resolves this store once for reuse during a command.
//
// Returned values remain private and independent of later store changes.
//
// Example:
//
//	snapshot, err := store.Snapshot(ctx, token)
//	if err != nil {
//		return err
//	}
//	fmt.Println(len(snapshot.Patterns()))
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
//	values, err := ValuesContext(ctx, File, token)
//	fmt.Println(len(values), err)
func WithSnapshot(ctx context.Context, snapshot *Snapshot) context.Context {
	return context.WithValue(ctx, snapshotKey{}, snapshot)
}

// WithSnapshots binds reviewed manifests to their resolved values.
//
// Paths must be absolute and canonical. Readers reject unregistered paths and
// later changes.
//
// Example:
//
//	ctx = WithSnapshots(ctx, snapshots)
//	values, err := ValuesContext(ctx, File, token)
//	fmt.Println(len(values), err)
func WithSnapshots(ctx context.Context, snapshots map[string]*Snapshot) context.Context {
	return context.WithValue(ctx, snapshotsKey{}, maps.Clone(snapshots))
}

// Patterns includes every resolved value and the service account token.
//
// Empty values do not create redaction patterns.
//
// Example:
//
//	patterns := snapshot.Patterns()
//	fmt.Println(len(patterns))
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
	if snapshots, bound := ctx.Value(snapshotsKey{}).(map[string]*Snapshot); bound {
		absolute, err := filepath.Abs(path)
		if err != nil {
			slog.Error("secrets.snapshot.path_failed", "path", path, "err", err)

			return nil, false, fmt.Errorf("resolve secret manifest path: %w", err)
		}

		canonical, err := filepath.EvalSymlinks(absolute)
		if err != nil {
			slog.Error("secrets.snapshot.canonical_path_failed", "path", path, "err", err)

			return nil, false, fmt.Errorf("resolve canonical secret manifest path: %w", err)
		}

		path = canonical
		snapshot, exists = snapshots[canonical]
		if !exists || snapshot == nil {
			return nil, false, errSnapshotChanged
		}
	}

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
		return nil, false, errSnapshotChanged
	}

	return maps.Clone(snapshot.values), true, nil
}
