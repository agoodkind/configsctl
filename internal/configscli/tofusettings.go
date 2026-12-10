package configscli

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"go.yaml.in/yaml/v4"
	"goodkind.io/configsctl/internal/guestrefs"
	"goodkind.io/configsctl/internal/installedsource"
	"goodkind.io/configsctl/internal/providerreleases"
	"goodkind.io/configsctl/internal/tofulock"
	"goodkind.io/configsctl/internal/tofusecrets"
)

const settingsFile = "configsctl.yml"

const tofuVariablePrefix = "TF_VAR_"

type settings struct {
	Tofu   tofuSettings   `yaml:"tofu"`
	Deploy deploySettings `yaml:"deploy"`
}

type deploySettings struct {
	LockHostVariables map[string][]string `yaml:"lock_host_variables"`
	// AbsentGuestNodes maps the second label of a host name to the
	// ansible_proxmox_host value of its Proxmox node.
	AbsentGuestNodes map[string]string `yaml:"absent_guest_nodes"`
}

type tofuSettings struct {
	guestReferences         guestrefs.Registry
	InstalledSource         *installedsource.Settings `yaml:"installed_source"`
	source                  *installedTofuSource
	runtimeSecrets          *tofusecrets.Environment
	ValidateGuestReferences bool   `yaml:"validate_guest_references"`
	ConfigurationRoot       string `yaml:"configuration_root"`
	// WorkspacesDir is a path relative to the repository root.
	WorkspacesDir string `yaml:"workspaces_dir"`
	// ProviderMirror resolves relative to the settings file directory.
	ProviderMirror   *string           `yaml:"provider_mirror"`
	ProviderReleases map[string]string `yaml:"provider_releases"`
	providerConfig   string
	// tofuSecretEnv exports a vault key <EnvKeyPrefix><NAME> as the
	// environment variable <NAME>.
	EnvKeyPrefix string                      `yaml:"env_key_prefix"`
	LockTargets  map[string]tofulock.Targets `yaml:"lock_targets"`
	// GuestModule specifies the module address indexed by service_name for guest plans.
	// An empty GuestModule disables the deploy plan gate.
	GuestModule  string                            `yaml:"guest_module"`
	GuestModules map[string]string                 `yaml:"guest_modules"`
	Credentials  map[string]tofuCredentialSettings `yaml:"credentials"`
}

func (t tofuSettings) guestWorkspaceDir() string {
	return filepath.Join(t.WorkspacesDir, guestWorkspaceName)
}

func (t tofuSettings) guestHosts() map[string]string {
	if t.GuestModules == nil {
		return t.LockTargets[tofuWorkspaceKey(t.guestWorkspaceDir())].GuestHosts
	}

	hosts := make(map[string]string)

	for _, target := range t.LockTargets {
		for _, host := range target.GuestHosts {
			hosts[host] = host
		}
	}

	return hosts
}

func loadSettings(path string) (settings, error) {
	return loadSettingsWithMirror(path, nil)
}

func loadSettingsWithMirror(path string, mirror *string) (settings, error) {
	return loadSettingsWithProviderMirror(path, mirror, true)
}

func loadNativeSettings(path string) (settings, error) {
	return loadSettingsWithProviderMirror(path, nil, false)
}

func loadSettingsWithProviderMirror(
	path string,
	mirror *string,
	resolveMirror bool,
) (settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		slog.Error("settings file read failed", "path", path, "err", err)
		return settings{}, fmt.Errorf("read %s: %w", path, err)
	}

	return parseSettings(data, path, mirror, resolveMirror)
}

func parseSettings(data []byte, path string, mirror *string, resolveMirror bool) (settings, error) {
	var loaded settings
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&loaded); err != nil {
		slog.Error("settings file parse failed", "path", path, "err", err)
		return loaded, fmt.Errorf("parse %s: %w", path, err)
	}

	if loaded.Tofu.WorkspacesDir == "" {
		return loaded, errors.New(path + ": tofu.workspaces_dir is empty")
	}

	if loaded.Tofu.EnvKeyPrefix == "" {
		return loaded, errors.New(path + ": tofu.env_key_prefix is empty")
	}

	if err := validateInstalledSourceSettings(loaded.Tofu); err != nil {
		return loaded, err
	}

	if mirror != nil {
		loaded.Tofu.ProviderMirror = mirror
	}

	if err := providerreleases.Validate(loaded.Tofu.ProviderReleases); err != nil {
		slog.Error("settings.provider_releases_invalid", "path", path, "err", err)
		return loaded, fmt.Errorf("validate %s: %w", path, err)
	}

	if loaded.Tofu.ProviderMirror != nil && resolveMirror {
		mirror, err := providerreleases.ResolveMirror(path, *loaded.Tofu.ProviderMirror)
		if err != nil {
			return loaded, fmt.Errorf("resolve the provider mirror in %s: %w", path, err)
		}

		loaded.Tofu.ProviderMirror = &mirror
	}

	if err := validateLockTargets(path, loaded.Tofu.LockTargets); err != nil {
		return loaded, err
	}

	if loaded.Tofu.ConfigurationRoot != "" && loaded.Tofu.LockTargets != nil {
		return loaded, errors.New(
			"tofu.configuration_root and tofu.lock_targets cannot both be set",
		)
	}

	if err := validateTofuCredentials(loaded.Tofu.Credentials); err != nil {
		return loaded, err
	}

	if err := validateEndpointCredentials(loaded.Tofu); err != nil {
		return loaded, err
	}

	if loaded.Tofu.GuestModule != "" && loaded.Tofu.guestHosts() == nil {
		return loaded, fmt.Errorf(
			"%s: tofu.guest_module requires tofu.lock_targets.%s.guest_hosts",
			path,
			tofuWorkspaceKey(loaded.Tofu.guestWorkspaceDir()),
		)
	}

	if loaded.Tofu.ConfigurationRoot == "" {
		if err := validateGuestPlans(loaded.Tofu); err != nil {
			return loaded, err
		}
	}

	return loaded, validateDeploySettings(path, loaded.Deploy)
}

func validateInstalledSourceSettings(tofu tofuSettings) error {
	if tofu.InstalledSource == nil {
		return nil
	}

	if err := tofu.InstalledSource.Validate(); err != nil {
		slog.Error("tofu.source.settings_invalid", "err", err)
		return fmt.Errorf("validate the installed source setting: %w", err)
	}

	for _, targets := range tofu.LockTargets {
		if strictExplicitSettings(tofu, targets) {
			return errors.New(
				"tofu.installed_source requires native configuration or local lock endpoints; use Git source for static remote lock endpoints",
			)
		}
	}

	return nil
}

func validateLockTargets(path string, lockTargets map[string]tofulock.Targets) error {
	if lockTargets != nil && len(lockTargets) == 0 {
		return errors.New(path + ": tofu.lock_targets is empty")
	}

	for _, workspace := range slices.Sorted(maps.Keys(lockTargets)) {
		if workspace == "" {
			return errors.New(path + ": tofu.lock_targets has an empty workspace path")
		}

		if tofuWorkspaceKey(workspace) != workspace {
			return fmt.Errorf(
				"%s: tofu.lock_targets.%s is not a clean slash-separated path",
				path,
				workspace,
			)
		}

		if err := lockTargets[workspace].Validate(); err != nil {
			slog.Error(
				"settings lock targets invalid",
				"path",
				path,
				"workspace",
				workspace,
				"err",
				err,
			)

			return fmt.Errorf("%s: tofu.lock_targets.%s: %w", path, workspace, err)
		}
	}

	return nil
}

func validateDeploySettings(path string, deploy deploySettings) error {
	for _, playbook := range slices.Sorted(maps.Keys(deploy.LockHostVariables)) {
		variables := deploy.LockHostVariables[playbook]
		if playbook == "" {
			return errors.New(path + ": deploy.lock_host_variables has an empty playbook name")
		}

		if len(variables) == 0 {
			return fmt.Errorf("%s: deploy.lock_host_variables.%s is empty", path, playbook)
		}

		if slices.Contains(variables, "") {
			return fmt.Errorf(
				"%s: deploy.lock_host_variables.%s has an empty variable name",
				path,
				playbook,
			)
		}
	}

	for _, label := range slices.Sorted(maps.Keys(deploy.AbsentGuestNodes)) {
		if label == "" {
			return errors.New(path + ": deploy.absent_guest_nodes has an empty host name label")
		}

		if deploy.AbsentGuestNodes[label] == "" {
			return fmt.Errorf(
				"%s: deploy.absent_guest_nodes.%s has an empty node name",
				path,
				label,
			)
		}
	}

	return nil
}

func tofuWorkspaceKey(workspaceDir string) string {
	return filepath.ToSlash(filepath.Clean(workspaceDir))
}
