//go:build unix

package main_test

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMigrationCLIPreparesWithSymlinkedSecretManifest(t *testing.T) {
	t.Parallel()
	migration := newCLIMigration(t)
	manifest := filepath.Join(migration.tree.root, "secrets.json")
	const target = "secret-references.json"
	if err := os.Rename(manifest, filepath.Join(migration.tree.root, target)); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(target, manifest); err != nil {
		t.Fatal(err)
	}

	migration.manifest.Commit = commitMigrationFixture(t, migration.tree, "secrets.json", target)
	migration.writeManifest(t)
	requireSuccess(t, migration.run(t, "prepare"), "migrate-state", "prepare")
}
