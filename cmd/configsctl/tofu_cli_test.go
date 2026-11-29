package main_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"

	ansiblevault "github.com/sosedoff/ansible-vault-go"
)

var configsctlBinary string

const raceBuildSetting = "-race"

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "gh" && os.Getenv(providerFixtureVariable) != "" {
		os.Exit(runProviderReleaseFixture())
	}

	if os.Getenv(planStreamsVariable) != "" {
		os.Exit(writePlanStreams())
	}

	if secret := os.Getenv(splitSecretVariable); secret != "" {
		os.Exit(writeSplitSecret(secret, os.Getenv(splitBetweenVariable), os.Args[1:]))
	}

	if filepath.Base(os.Args[0]) == "tofu" {
		os.Exit(runProviderTofuFixture())
	}

	os.Exit(runWithBuiltBinary(m))
}

func runWithBuiltBinary(m *testing.M) int {
	buildDir, err := os.MkdirTemp("", "configsctl-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create build directory: %v\n", err)
		return 1
	}

	defer func() { _ = os.RemoveAll(buildDir) }()

	configsctlBinary = filepath.Join(buildDir, "configsctl")
	buildArgs := []string{"build"}
	if raceEnabled() {
		buildArgs = append(buildArgs, "-race")
	}

	buildArgs = append(buildArgs, "-o", configsctlBinary, ".")
	build := exec.CommandContext(context.Background(), "go", buildArgs...)
	output, err := build.CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build configsctl: %v\n%s", err, output)
		return 1
	}

	return m.Run()
}

func raceEnabled() bool {
	info, found := debug.ReadBuildInfo()
	if !found {
		return false
	}

	for _, setting := range info.Settings {
		if setting.Key == raceBuildSetting && setting.Value == "true" {
			return true
		}
	}

	return false
}

// Each vault value has at least 16 characters.
// Tests identify exported values by their distinct lengths.
const (
	vaultUnlockText    = "fixture-phrase"
	vaultAlphaValue    = "alpha-secret-value-001"
	vaultBetaValue     = "beta-secret-value-00000002"
	vaultRootValue     = "root-secret-value-000000000003"
	vaultPrefixedValue = "prefixed-secret-value-0000000000004"
	vaultOtherValue    = "unrelated-secret-value-00000000000005"
	plainSettingValue  = "value"
)

const localBackend = `
terraform {
  backend "local" {
    path = "%s"
  }
}
`

const rootWorkspace = `
variable "vault_root" {
  type = string
}

output "root_length" {
  value = length(var.vault_root)
}
`

const alphaWorkspace = `
variable "vault_alpha" {
  type = string
}

variable "prefixed" {
  type    = string
  default = ""
}

variable "plain_setting" {
  type    = string
  default = "value"
}

output "alpha_length" {
  value = length(var.vault_alpha)
}

output "prefixed_length" {
  value = length(var.prefixed)
}

output "plain_length" {
  value = length(var.plain_setting)
}
`

const betaWorkspaceJSON = `{
  "terraform": {"backend": {"local": {"path": "beta.tfstate"}}},
  "variable": {"vault_beta": {"type": "string"}},
  "output": {"beta_length": {"value": "${length(var.vault_beta)}"}}
}`

const sharedModule = `
variable "vault_shared" {
  type    = string
  default = ""
}
`

const settingsContent = "tofu:\n  workspaces_dir: workspaces\n  env_key_prefix: fixture_env_\n"

type configsTree struct {
	root       string
	home       string
	workspaces string
}

type commandResult struct {
	stdout   string
	stderr   string
	exitCode int
}

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create directory for %s: %v", path, err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// The shared module has no backend block.
func newConfigsTree(t *testing.T) configsTree {
	t.Helper()
	return newConfigsTreeAt(t, t.TempDir())
}

func newConfigsTreeAt(t *testing.T, base string) configsTree {
	t.Helper()
	tree := configsTree{
		root:       filepath.Join(base, "configs"),
		home:       filepath.Join(base, "home"),
		workspaces: filepath.Join(base, "configs", "workspaces"),
	}
	writeFixtureFile(
		t,
		filepath.Join(tree.root, "configsctl.yml"),
		workspaceFixture(t, "native-defaults.yml"),
	)

	writeFixtureFile(
		t,
		filepath.Join(tree.workspaces, "backend.tf"),
		fmt.Sprintf(localBackend, "root.tfstate"),
	)
	writeFixtureFile(t, filepath.Join(tree.workspaces, "main.tf"), rootWorkspace)
	writeFixtureFile(
		t,
		filepath.Join(tree.workspaces, "alpha", "backend.tf"),
		fmt.Sprintf(localBackend, "alpha.tfstate"),
	)
	writeFixtureFile(t, filepath.Join(tree.workspaces, "alpha", "main.tf"), alphaWorkspace)
	writeFixtureFile(t, filepath.Join(tree.workspaces, "beta", "main.tf.json"), betaWorkspaceJSON)
	writeFixtureFile(t, filepath.Join(tree.workspaces, "shared", "main.tf"), sharedModule)

	passwordFile := filepath.Join(tree.home, ".config", "ansible", "vault.pass")
	writeFixtureFile(t, passwordFile, vaultUnlockText+"\n")

	vaultContent := "vault_alpha: " + vaultAlphaValue + "\n" +
		"vault_beta: " + vaultBetaValue + "\n" +
		"vault_root: " + vaultRootValue + "\n" +
		"fixture_env_TF_VAR_prefixed: " + vaultPrefixedValue + "\n" +
		"vault_unrelated: " + vaultOtherValue + "\n"
	vaultFile := filepath.Join(tree.root, "ansible", "inventory", "group_vars", "all", "vault.yml")
	if err := os.MkdirAll(filepath.Dir(vaultFile), 0o700); err != nil {
		t.Fatalf("create vault directory: %v", err)
	}

	if err := ansiblevault.EncryptFile(vaultFile, vaultContent, vaultUnlockText); err != nil {
		t.Fatalf("encrypt vault: %v", err)
	}

	writeFixtureFile(t, filepath.Join(tree.root, ".gitignore"), sourceFixtureIgnore)
	sourceGit(t, tree, "init", "--initial-branch=main")
	publishConfigsTree(t, tree)

	return tree
}

func runConfigsctl(t *testing.T, tree configsTree, args ...string) commandResult {
	t.Helper()
	return runConfigsctlWithPath(t, tree, os.Getenv("PATH"), args...)
}

func runConfigsctlWithPath(
	t *testing.T,
	tree configsTree,
	path string,
	args ...string,
) commandResult {
	t.Helper()
	return runConfigsctlWithEnv(t, tree, path, nil, args...)
}

func runConfigsctlWithEnv(
	t *testing.T,
	tree configsTree,
	path string,
	extraEnv []string,
	args ...string,
) commandResult {
	t.Helper()
	tempDir := filepath.Join(tree.root, "tmp")
	if len(args) != 0 && args[0] == "deploy" {
		var err error
		tempDir, err = os.MkdirTemp(shortTempRoot, "configscli-*")
		if err != nil {
			t.Fatalf("create a short deploy TMPDIR: %v", err)
		}

		t.Cleanup(func() { _ = os.RemoveAll(tempDir) })
	} else if err := os.MkdirAll(tempDir, 0o700); err != nil {
		t.Fatalf("create TMPDIR: %v", err)
	}

	command := exec.CommandContext(context.Background(), configsctlBinary, args...)
	command.Dir = tree.root
	command.Env = append(
		[]string{
			"PATH=" + path,
			"HOME=" + tree.home,
			"TMPDIR=" + tempDir,
		},
		extraEnv...,
	)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	runErr := command.Run()
	result := commandResult{stdout: stdout.String(), stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case runErr == nil:
		result.exitCode = 0
	case errors.As(runErr, &exitErr):
		result.exitCode = exitErr.ExitCode()
	default:
		t.Fatalf("run configsctl %v: %v", args, runErr)
	}

	appendFailedRunLogs(t, &result, tempDir)

	return result
}

func appendFailedRunLogs(t *testing.T, result *commandResult, directory string) {
	t.Helper()
	if result.exitCode == 0 {
		return
	}

	paths, err := filepath.Glob(filepath.Join(directory, "configs-runs", "*.log"))
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range paths {
		log, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		result.stderr += "\n" + string(log)
	}
}

func requireTofu(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tofu"); err != nil {
		t.Skip("tofu is not installed")
	}
}

func requireSuccess(t *testing.T, result commandResult, args ...string) {
	t.Helper()
	if result.exitCode != 0 {
		t.Fatalf(
			"configsctl %v exited %d\nstdout: %s\nstderr: %s",
			args,
			result.exitCode,
			result.stdout,
			result.stderr,
		)
	}
}

// An empty workspace selects the workspaces directory.
func tofuArgs(workspace string, tofuCommand ...string) []string {
	args := []string{"tofu"}
	if workspace != "" {
		args = append(args, workspace)
	}

	return append(args, tofuCommand...)
}

func applyWorkspace(t *testing.T, tree configsTree, workspace string) {
	t.Helper()
	initArgs := tofuArgs(workspace, "init", "-input=false")
	requireSuccess(t, runConfigsctl(t, tree, initArgs...), initArgs...)
	publishConfigsTree(t, tree)
	applyArgs := tofuArgs(workspace, "apply", "-auto-approve", "-input=false")
	requireSuccess(t, runConfigsctl(t, tree, applyArgs...), applyArgs...)
}

func readOutput(t *testing.T, tree configsTree, workspace, name string) string {
	t.Helper()
	args := tofuArgs(workspace, "output", "-raw", name)
	result := runConfigsctl(t, tree, args...)
	requireSuccess(t, result, args...)

	return result.stdout
}

func requireOutputLength(t *testing.T, tree configsTree, workspace, name, value string) {
	t.Helper()
	want := strconv.Itoa(len(value))
	if got := readOutput(t, tree, workspace, name); got != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}

func requireFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("want %s to exist: %v", path, err)
	}
}

func requireNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err == nil {
		t.Fatalf("want %s to be absent", path)
	}
}

func TestTofuRunsInTheSelectedWorkspace(t *testing.T) {
	requireTofu(t)
	tree := newConfigsTree(t)

	applyWorkspace(t, tree, "alpha")
	requireFile(t, filepath.Join(tree.workspaces, "alpha", "alpha.tfstate"))
	requireNoFile(t, filepath.Join(tree.workspaces, "root.tfstate"))

	applyWorkspace(t, tree, "beta")
	requireFile(t, filepath.Join(tree.workspaces, "beta", "beta.tfstate"))

	applyWorkspace(t, tree, "")
	requireFile(t, filepath.Join(tree.workspaces, "root.tfstate"))
}

func TestTofuPassesAModuleDirectoryNameToTofu(t *testing.T) {
	requireTofu(t)
	tree := newConfigsTree(t)

	result := runConfigsctl(t, tree, "tofu", "shared", "plan")
	if result.exitCode == 0 {
		t.Fatalf(
			"configsctl tofu shared plan succeeded, want tofu to reject the argument\nstdout: %s",
			result.stdout,
		)
	}
}

func TestTofuExportsVaultValuesForDeclaredVariables(t *testing.T) {
	requireTofu(t)
	tree := newConfigsTree(t)

	applyWorkspace(t, tree, "alpha")
	requireOutputLength(t, tree, "alpha", "alpha_length", vaultAlphaValue)
	requireOutputLength(t, tree, "alpha", "plain_length", plainSettingValue)

	applyWorkspace(t, tree, "beta")
	requireOutputLength(t, tree, "beta", "beta_length", vaultBetaValue)

	applyWorkspace(t, tree, "")
	requireOutputLength(t, tree, "", "root_length", vaultRootValue)
}

func TestTofuExportsVaultKeysWithTheEnvironmentPrefix(t *testing.T) {
	requireTofu(t)
	tree := newConfigsTree(t)

	applyWorkspace(t, tree, "alpha")
	requireOutputLength(t, tree, "alpha", "prefixed_length", vaultPrefixedValue)
}

func TestTofuWithoutRootBackendListsChildWorkspaces(t *testing.T) {
	tree := newConfigsTree(t)
	if err := os.Remove(filepath.Join(tree.workspaces, "backend.tf")); err != nil {
		t.Fatalf("remove root backend: %v", err)
	}

	result := runConfigsctl(t, tree, "tofu", "plan")
	if result.exitCode == 0 {
		t.Fatal("configsctl tofu plan succeeded without a root backend or a workspace name")
	}

	if !strings.Contains(result.stderr, "alpha, beta") {
		t.Fatalf("stderr = %q, want it to list the workspaces alpha, beta", result.stderr)
	}

	if strings.Contains(result.stderr, "shared") {
		t.Fatalf("stderr = %q, want it to omit the module directory", result.stderr)
	}
}

func TestTofuAcceptsDeployLockHostVariables(t *testing.T) {
	requireTofu(t)
	tree := newConfigsTree(t)
	content := settingsContent + "deploy:\n  lock_host_variables:\n    deploy-mwan: [mwan_proxmox_delegate]\n"
	writeFixtureFile(t, filepath.Join(tree.root, "configsctl.yml"), content)

	args := tofuArgs("alpha", "version")
	requireSuccess(t, runConfigsctl(t, tree, args...), args...)
}

const lockTargetsSettingsForm = `  lock_targets:
    workspaces:
      module_hosts:
        module.vault: vault
        module.suburban: suburban
      module_key_hosts:
        module.overlay:
          poweredge: poweredge
          suburban: suburban
          vault: vault
    workspaces/alpha:
      node_hosts:
        suburban: suburban
        poweredge: poweredge
        vault: vault
      guest_hosts:
        suburban/224: clyde_suburban
      lock_free_types:
        - mwan_network_config
`

func TestTofuAcceptsLockTargets(t *testing.T) {
	requireTofu(t)
	tree := newConfigsTree(t)
	writeFixtureFile(
		t,
		filepath.Join(tree.root, "configsctl.yml"),
		settingsContent+lockTargetsSettingsForm,
	)

	args := tofuArgs("alpha", "version")
	requireSuccess(t, runConfigsctl(t, tree, args...), args...)
}

func TestTofuRejectsInvalidSettingsFile(t *testing.T) {
	cases := []struct {
		name     string
		content  string
		fragment string
	}{
		{
			name:     "missing prefix",
			content:  "tofu:\n  workspaces_dir: workspaces\n",
			fragment: "env_key_prefix",
		},
		{
			name:     "missing workspaces directory",
			content:  "tofu:\n  env_key_prefix: fixture_env_\n",
			fragment: "workspaces_dir",
		},
		{
			name:     "unknown key",
			content:  settingsContent + "  extra: 1\n",
			fragment: "extra",
		},
		{
			name:     "removed module key",
			content:  "tofu:\n  module_dir: workspaces\n  env_key_prefix: fixture_env_\n",
			fragment: "module_dir",
		},
		{
			name:     "empty lock host variable list",
			content:  settingsContent + "deploy:\n  lock_host_variables:\n    deploy-mwan: []\n",
			fragment: "deploy.lock_host_variables.deploy-mwan is empty",
		},
		{
			name:     "empty lock host variable name",
			content:  settingsContent + "deploy:\n  lock_host_variables:\n    deploy-mwan: [\"\"]\n",
			fragment: "empty variable name",
		},
		{
			name:     "empty lock-free type list",
			content:  settingsContent + "  lock_targets:\n    workspaces:\n      node_hosts:\n        suburban: suburban\n      lock_free_types: []\n",
			fragment: "lock_free_types is empty",
		},
		{
			name:     "empty lock-free type name",
			content:  settingsContent + "  lock_targets:\n    workspaces:\n      node_hosts:\n        suburban: suburban\n      lock_free_types: [\"\"]\n",
			fragment: "lock_free_types has an empty type name",
		},
		{
			name:     "unknown deploy key",
			content:  settingsContent + "deploy:\n  lock_hosts:\n    deploy-mwan: [mwan_proxmox_delegate]\n",
			fragment: "lock_hosts",
		},
		{
			name:     "empty lock targets",
			content:  settingsContent + "  lock_targets: {}\n",
			fragment: "tofu.lock_targets is empty",
		},
		{
			name:     "empty lock target map",
			content:  settingsContent + "  lock_targets:\n    workspaces:\n      node_hosts: {}\n",
			fragment: "tofu.lock_targets.workspaces: node_hosts is empty",
		},
		{
			name:     "empty lock target module key map",
			content:  settingsContent + "  lock_targets:\n    workspaces:\n      module_key_hosts:\n        module.overlay: {}\n",
			fragment: "module_key_hosts.module.overlay is empty",
		},
		{
			name:     "empty lock target key",
			content:  settingsContent + "  lock_targets:\n    workspaces:\n      module_hosts:\n        \"\": vault\n",
			fragment: "module_hosts has an empty key",
		},
		{
			name:     "empty lock target host",
			content:  settingsContent + "  lock_targets:\n    workspaces:\n      module_hosts:\n        module.vault: \"\"\n",
			fragment: "module_hosts.module.vault has an empty host name",
		},
		{
			name:     "unknown lock target key",
			content:  settingsContent + "  lock_targets:\n    workspaces:\n      host_map:\n        a: b\n",
			fragment: "host_map",
		},
	}
	for _, testCase := range cases {
		t.Run(
			testCase.name,
			func(t *testing.T) {
				tree := newConfigsTree(t)
				writeFixtureFile(t, filepath.Join(tree.root, "configsctl.yml"), testCase.content)

				result := runConfigsctl(t, tree, "tofu", "plan")
				if result.exitCode == 0 {
					t.Fatalf("configsctl tofu plan accepted %q", testCase.content)
				}

				if !strings.Contains(result.stderr, testCase.fragment) {
					t.Fatalf("stderr = %q, want it to mention %q", result.stderr, testCase.fragment)
				}
			},
		)
	}
}
