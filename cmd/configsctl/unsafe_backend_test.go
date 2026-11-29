package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetirementRejectsUnsafeBackendDependencies(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("TF_VAR_vault_tofu_state_passphrase", "")

	for _, scenario := range []string{
		"absolute",
		"escape",
		"symlink",
		"untracked",
		"missing",
		"invalid-json",
		"invalid-utf8",
		"cycle",
		"variable",
		"function",
	} {
		t.Run(
			scenario,
			func(t *testing.T) {
				repository := t.TempDir()
				root := filepath.Join(repository, "opentofu", "site", "service")
				settings := filepath.Join(
					repository,
					"opentofu",
					"modules",
					"contracts",
					"state-backend.json",
				)
				retirementRun(t, repository, "git", "init", "-q")
				retirementSave(
					t,
					filepath.Join(repository, "configsctl.yml"),
					[]byte("tofu:\n  workspaces_dir: opentofu\n"),
				)
				retirementInstall(t, root, "backend.tf", "static-backend.tf")
				retirementInstall(t, root, "main.tf", "static-removed.tf")
				retirementInstall(
					t,
					repository,
					"opentofu/modules/contracts/state-backend.json",
					"static-settings.json",
				)
				configureUnsafeBackend(t, scenario, root, settings)
				base := retirementCommit(t, repository)
				retirementDrop(t, filepath.Join(root, "main.tf"))
				head := retirementCommit(t, repository)
				err := verifyRetirement(t, repository, base, head)
				if err == nil || !strings.Contains(err.Error(), "backend settings require static") {
					t.Fatalf("the verifier accepted unsupported backend dependencies: %v", err)
				}

				if strings.Contains(err.Error(), "private-backend-value") {
					t.Fatal("the verifier disclosed a backend dependency value")
				}
			},
		)
	}
}

func configureUnsafeBackend(t *testing.T, scenario, root, settings string) {
	t.Helper()
	backendFile := filepath.Join(root, "backend.tf")
	backend, err := os.ReadFile(backendFile)
	if err != nil {
		t.Fatal(err)
	}

	source := string(backend)
	const originalPath = "${path.root}/../../modules/contracts/state-backend.json"
	switch scenario {
	case "absolute", "escape", "symlink":
		external := filepath.Join(t.TempDir(), "settings.json")
		retirementInstall(t, filepath.Dir(external), "settings.json", "static-settings.json")
		switch scenario {
		case "absolute":
			source = strings.ReplaceAll(source, originalPath, external)
		case "escape":
			relative, err := filepath.Rel(root, external)
			if err != nil {
				t.Fatal(err)
			}

			source = strings.ReplaceAll(source, originalPath, filepath.ToSlash(relative))
		case "symlink":
			retirementDrop(t, settings)
			if err := os.Symlink(external, settings); err != nil {
				t.Fatal(err)
			}
		}
	case "untracked":
		retirementSave(
			t,
			filepath.Join(filepath.Dir(settings), ".gitignore"),
			[]byte("state-backend.json\n"),
		)
	case "missing":
		retirementDrop(t, settings)
	case "invalid-json":
		retirementSave(t, settings, []byte("private-backend-value"))
	case "invalid-utf8":
		retirementSave(t, settings, []byte{0xff})
	case "cycle":
		source = strings.ReplaceAll(source, "local.settings.path", "local.backend_path")
	case "variable":
		source = strings.ReplaceAll(source, "local.settings.path", "var.unavailable")
	case "function":
		source = strings.ReplaceAll(source, "jsondecode(", "unsupported(")
	default:
		t.Fatalf("unknown scenario %q", scenario)
	}

	retirementSave(t, backendFile, []byte(source))
}
