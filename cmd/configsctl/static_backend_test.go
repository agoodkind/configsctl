package main_test

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetirementSharedBackend(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("TF_WORKSPACE", "")
	t.Setenv("TF_DATA_DIR", "")
	t.Setenv("TF_VAR_fixture_value", "fixture")
	passphrase := rand.Text()
	const variable = "TF_VAR_vault_tofu_state_passphrase"
	t.Setenv(variable, passphrase)
	repository := t.TempDir()
	root := filepath.Join(repository, "opentofu", "site", "service")
	settings := "opentofu/modules/contracts/state-backend.json"
	retirementRun(t, repository, "git", "init", "-q")
	retirementSave(t, filepath.Join(repository, ".gitignore"), []byte(".terraform/\n*.tfstate*\n"))
	retirementSave(
		t,
		filepath.Join(repository, "configsctl.yml"),
		[]byte("tofu:\n  workspaces_dir: opentofu\n"),
	)
	retirementBackend(t, root)
	retirementInstall(t, root, "main.tf", "static-resource.tf")
	retirementRun(t, root, "tofu", "init", "-input=false", "-no-color")
	retirementRun(t, root, "tofu", "apply", "-auto-approve", "-input=false")
	statePath := filepath.Join(root, "runtime.tfstate")
	state, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	retirementInstall(t, root, "main.tf", "static-removed.tf")
	base := retirementCommit(t, repository)
	retirementInstall(t, root, "backend.tf", "static-backend.tf")
	retirementInstall(t, repository, settings, "static-settings.json")
	shared := retirementCommit(t, repository)

	// Equivalent backends retain retirement instructions without state credentials.
	t.Setenv(variable, "")
	if err := verifyRetirement(t, repository, base, shared); err != nil {
		t.Fatalf("shared settings changed the backend identity: %v", err)
	}

	// Working files cannot override the committed settings used for comparison.
	retirementInstall(t, repository, settings, "static-redirect.json")
	if err := verifyRetirement(t, repository, base, shared); err != nil {
		t.Fatalf("comparison read uncommitted settings: %v", err)
	}

	redirected := retirementCommit(t, repository)
	t.Setenv(variable, passphrase)
	requireRetainedStaticState(t, repository, shared, redirected)
	retirementInstall(t, repository, settings, "static-settings.json")
	retirementDrop(t, filepath.Join(root, "main.tf"))
	removed := retirementCommit(t, repository)
	// Inspection must materialize the base backend without copying unrelated locals.
	requireRetainedStaticState(t, repository, shared, removed)
	current, err := os.ReadFile(statePath)
	if err != nil || !bytes.Equal(current, state) {
		t.Fatal("retirement verification changed the original encrypted state")
	}
}

func requireRetainedStaticState(t *testing.T, repository, base, head string) {
	t.Helper()
	err := verifyRetirement(t, repository, base, head)
	if err == nil || !strings.Contains(err.Error(), `still contains a retired address`) {
		t.Fatalf("the verifier did not inspect the original state: %v", err)
	}
}
