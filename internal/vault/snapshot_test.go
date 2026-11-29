package vault_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goodkind.io/configsctl/internal/vault"
)

func TestSnapshotsSelectReviewedManifestAndRejectLaterChanges(t *testing.T) {
	const token = "synthetic snapshot authentication"
	snapshots := make(map[string]*vault.Snapshot)

	for _, keep := range []string{"alpha", "beta"} {
		_, backend, path, manifest := newFixture(t)
		for key := range manifest.Secrets {
			if key != keep {
				delete(manifest.Secrets, key)
			}
		}

		content, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}

		store, err := vault.NewStore(path, manifest, backend)
		if err != nil {
			t.Fatal(err)
		}

		snapshot, err := store.Snapshot(context.Background(), token)
		if err != nil {
			t.Fatal(err)
		}

		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}

		snapshots[canonical] = snapshot
	}

	ctx := vault.WithSnapshots(context.Background(), snapshots)
	for path := range snapshots {
		manifest, err := vault.ReadManifest(path)
		if err != nil {
			t.Fatal(err)
		}

		values, err := vault.ValuesContext(ctx, path, token)
		if err != nil || len(values) != 1 {
			t.Fatalf("reviewed manifest resolution failed: %v", err)
		}

		for key := range manifest.Secrets {
			if values[key] != key+" original value" {
				t.Fatal("reader selected another manifest's values")
			}
		}

		if err := os.WriteFile(path, []byte(`{"version":1,"secrets":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		if values, err := vault.ValuesContext(ctx, path, token); err == nil || values != nil {
			t.Fatal("reader accepted a changed reviewed manifest")
		}
	}

	unknown := filepath.Join(t.TempDir(), vault.File)
	if values, err := vault.ValuesContext(ctx, unknown, token); err == nil || values != nil {
		t.Fatal("reader accepted an unreviewed manifest")
	}
}

func TestSnapshotsReadReviewedManifestThroughSymlink(t *testing.T) {
	store, _, path, _ := newFixture(t)
	const token = "synthetic snapshot authentication"
	snapshot, err := store.Snapshot(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}

	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}

	alias := filepath.Join(t.TempDir(), "reviewed-manifest.json")
	if err := os.Symlink(canonical, alias); err != nil {
		t.Fatal(err)
	}

	ctx := vault.WithSnapshots(
		context.Background(),
		map[string]*vault.Snapshot{canonical: snapshot},
	)
	value, err := vault.SecretContext(ctx, "alpha", alias, token)
	if err != nil || value != "alpha original value" {
		t.Fatalf("reviewed manifest alias failed: %v", err)
	}
}

func TestSnapshotRejectsChangedInputsBeforeResolution(t *testing.T) {
	for _, change := range []string{"manifest", "authentication"} {
		t.Run(
			change,
			func(t *testing.T) {
				store, backend, path, manifest := newFixture(t)
				const originalToken = "synthetic snapshot authentication"
				snapshot, err := store.Snapshot(context.Background(), originalToken)
				if err != nil {
					t.Fatal(err)
				}

				token := originalToken
				if change == "manifest" {
					delete(manifest.Secrets, "alpha")
					content, err := json.Marshal(manifest)
					if err != nil {
						t.Fatal(err)
					}

					if err := os.WriteFile(path, content, 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					token = "changed synthetic authentication"
				}

				ctx := vault.WithSnapshot(context.Background(), snapshot)
				values, err := vault.ValuesContext(ctx, path, token)
				if err == nil || !strings.Contains(
					err.Error(),
					"rerun the command",
				) || values != nil {
					t.Fatalf("changed inputs did not stop bulk resolution: %v", err)
				}

				value, err := vault.SecretContext(ctx, "beta", path, token)
				if err == nil || !strings.Contains(
					err.Error(),
					"rerun the command",
				) || value != "" {
					t.Fatalf("changed inputs did not stop field resolution: %v", err)
				}

				if backend.batchCalls != 1 {
					t.Fatalf("changed inputs triggered another batch: %d", backend.batchCalls)
				}
			},
		)
	}
}
