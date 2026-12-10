package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
	"goodkind.io/configsctl/internal/testsecrets"
	"goodkind.io/configsctl/internal/vault"
)

func secretFixtureEnvironment(tree configsTree) []string {
	return testsecrets.Environment(tree.home)
}

func TestSecretCommandsRequireManifestAndToken(t *testing.T) {
	tree := newConfigsTree(t)
	missingToken := runConfigsctlWithEnv(
		t,
		tree,
		os.Getenv("PATH"),
		[]string{"OP_SERVICE_ACCOUNT_TOKEN="},
		"secret",
		"vault_alpha",
	)
	if missingToken.exitCode == 0 ||
		!strings.Contains(missingToken.stderr, "OP_SERVICE_ACCOUNT_TOKEN") {
		t.Fatalf("secret did not require its token: %s", missingToken.stderr)
	}

	if err := os.Remove(filepath.Join(tree.root, vault.File)); err != nil {
		t.Fatal(err)
	}

	missingManifest := runConfigsctl(t, tree, "secret", "vault_alpha")
	if missingManifest.exitCode == 0 || !strings.Contains(missingManifest.stderr, vault.File) {
		t.Fatalf("secret did not require its manifest: %s", missingManifest.stderr)
	}
}

func TestLintAndVersionDoNotRequireServiceAccountToken(t *testing.T) {
	tree := newConfigsTree(t)
	path := filepath.Join(tree.root, "template.j2")
	writeFixtureFile(t, path, "plain template\n")

	for _, args := range [][]string{{"version"}, {"lint", path}} {
		result := runConfigsctlWithEnv(
			t,
			tree,
			os.Getenv("PATH"),
			[]string{"OP_SERVICE_ACCOUNT_TOKEN="},
			args...,
		)
		requireSuccess(t, result, args...)
	}
}

// Register fields before the CLI updates their values through the SDK boundary.
func registerFixtureSecretKeys(t *testing.T, tree configsTree, input string) {
	t.Helper()
	var values map[string]string
	if err := yaml.Unmarshal([]byte(input), &values); err != nil {
		t.Fatal(err)
	}

	manifest, err := vault.ReadManifest(filepath.Join(tree.root, vault.File))
	if err != nil {
		t.Fatal(err)
	}

	missing := map[string]string{}

	for key := range values {
		if _, exists := manifest.Secrets[key]; !exists {
			missing[key] = "synthetic-uninitialized-field-value"
		}
	}

	testsecrets.Register(t, tree.root, tree.home, missing)
}
