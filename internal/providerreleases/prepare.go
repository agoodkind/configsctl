package providerreleases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"goodkind.io/configsctl/internal/tofuargs"
)

// Request supplies the verified configuration root and its OpenTofu invocation.
type Request struct {
	Releases    map[string]string
	Mirror      *string
	Workspace   string
	Root        string
	Args        []string
	Environment []string
	SavedPlan   string
	Installed   bool
	Run         func(context.Context, []string, []string) error
}

// Prepared contains the updated OpenTofu environment and workspace lease.
type Prepared struct {
	Context       context.Context
	Environment   []string
	Configuration string
	Release       func()
	Initialized   bool
}

type providerPreparation struct {
	Request
	configuration string
}

// Prepare selects providers and initializes OpenTofu under the workspace lease.
func Prepare(ctx context.Context, input Request) (Prepared, error) {
	if len(input.Releases) == 0 {
		return Prepared{
			Context:       ctx,
			Environment:   input.Environment,
			Configuration: "",
			Release:       func() {},
			Initialized:   false,
		}, nil
	}

	release, err := leaseProviderWorkspace(input.Workspace)
	if err != nil {
		return Prepared{}, err
	}

	request := providerPreparation{Request: input, configuration: ""}
	prepared, initialized, err := request.prepare(ctx)
	if err != nil {
		release()
		return Prepared{}, err
	}

	return Prepared{
		Context:       prepared,
		Environment:   request.Environment,
		Configuration: request.configuration,
		Release:       release,
		Initialized:   initialized,
	}, nil
}

// ChangesLock reports whether an invocation needs provider preparation.
// Help and inspection commands use the provider installation already present.
func ChangesLock(args []string) bool {
	if tofuargs.BooleanArgument(args, "help", false) || tofuargs.BooleanArgument(args, "h", false) {
		return false
	}

	switch tofuargs.Subcommand(args) {
	case tofuInit, tofuargs.Plan, tofuargs.Apply, tofuargs.Destroy:
		return true
	default:
		return false
	}
}

func (request *providerPreparation) prepare(ctx context.Context) (context.Context, bool, error) {
	root := request.Root
	lockPath := filepath.Join(root, providerLockName)
	current, err := readProviderLock(lockPath)
	if err != nil {
		return ctx, false, err
	}

	persistent, err := request.installedLock(current)
	if err != nil {
		return ctx, false, err
	}

	if !ChangesLock(request.Args) {
		if persistent.exists {
			if err := writeProviderFile(lockPath, persistent.data); err != nil {
				return ctx, false, err
			}
		}

		return ctx, false, request.configureMirror()
	}

	if err := rejectProviderSourceOverrides(request.Args); err != nil {
		return ctx, false, err
	}

	seed, err := readProviderLock(filepath.Join(root, providerSeedName))
	if err != nil {
		return ctx, false, err
	}

	base := current
	if persistent.exists {
		base = persistent
	}

	if seed.exists {
		base = seed
	}

	if request.SavedPlan != "" {
		return request.restorePlan(ctx, request.SavedPlan, lockPath, current, seed.exists)
	}

	return request.selectReleases(ctx, lockPath, current, base, seed.exists)
}

func rejectProviderSourceOverrides(args []string) error {
	for _, argument := range args {
		if argument == "--" {
			break
		}

		if !strings.HasPrefix(argument, "-") {
			continue
		}

		option, _, _ := strings.Cut(strings.TrimLeft(argument, "-"), "=")
		if option == "chdir" || option == "from-module" {
			return fmt.Errorf(
				"tofu.provider_releases requires selecting source through configsctl tofu <workspace>; remove -%s",
				option,
			)
		}
	}

	return nil
}

func (request *providerPreparation) installedLock(
	current providerLockFile,
) (providerLockFile, error) {
	if !request.Installed || current.exists {
		return providerLockFile{}, nil
	}

	return readProviderLock(request.installedLockPath())
}

func (request *providerPreparation) installedLockPath() string {
	root := request.Root
	return filepath.Join(
		providerDataDirectory(root, request.Environment),
		"configsctl.providers.lock.hcl",
	)
}

func (request *providerPreparation) selectReleases(
	ctx context.Context,
	lockPath string,
	current providerLockFile,
	base providerLockFile,
	seeded bool,
) (context.Context, bool, error) {
	sources, err := requiredReleaseSources(ctx, *request)
	if err != nil {
		return ctx, false, err
	}

	if len(sources) == 0 && !seeded {
		return ctx, false, request.configureMirror()
	}

	if err := requireWritableProviderLock(
		ctx,
		request.Workspace,
		request.Installed,
		current,
	); err != nil {
		return ctx, false, err
	}

	if tofuargs.Subcommand(request.Args) == "init" &&
		tofuargs.BooleanArgument(request.Args, "upgrade", false) {
		return ctx, false, errors.New(
			"remove -upgrade from init; tofu.provider_releases preserves third-party provider selections",
		)
	}

	record := providerPlanRecord{Releases: nil, Lock: nil, path: ""}
	rows, err := request.discoverReleases(ctx, sources, &record)
	if err != nil {
		return ctx, false, err
	}

	mirror, err := request.installReleases(ctx, rows)
	if err != nil {
		return ctx, false, err
	}

	record.Lock, err = seedProviderLock(base.data, request.Releases, rows, mirror)
	if err != nil {
		return ctx, false, err
	}

	return request.initialize(ctx, lockPath, current, record)
}

func (request *providerPreparation) discoverReleases(
	ctx context.Context,
	sources []string,
	record *providerPlanRecord,
) ([]pinRow, error) {
	if len(sources) == 0 {
		return nil, nil
	}

	platform, err := hostProviderPlatform()
	if err != nil {
		return nil, err
	}

	rows := make([]pinRow, 0, len(sources))
	for _, source := range sources {
		selection, err := latestProviderRelease(ctx, source, request.Releases[source], platform)
		if err != nil {
			return nil, err
		}

		row, err := selection.row(request.Releases, platform)
		if err != nil {
			return nil, err
		}

		record.Releases = append(record.Releases, selection)
		rows = append(rows, row)
	}

	return rows, nil
}

func (request *providerPreparation) restorePlan(
	ctx context.Context,
	plan string,
	lockPath string,
	current providerLockFile,
	seeded bool,
) (context.Context, bool, error) {
	record, err := loadProviderPlan(plan)
	if errors.Is(err, os.ErrNotExist) && !seeded {
		sources, sourceErr := requiredReleaseSources(ctx, *request)
		if sourceErr != nil {
			return ctx, false, sourceErr
		}

		if len(sources) == 0 {
			return ctx, false, request.configureMirror()
		}
	}

	if err != nil {
		return ctx, false, fmt.Errorf(
			"regenerate the saved plan with configsctl tofu plan; its provider record is unavailable or invalid: %w",
			err,
		)
	}

	rows, err := record.rows(request.Releases)
	if err != nil {
		return ctx, false, fmt.Errorf(
			"regenerate the saved plan with configsctl tofu plan; its provider record is invalid: %w",
			err,
		)
	}

	if err := requireWritableProviderLock(
		ctx,
		request.Workspace,
		request.Installed,
		current,
	); err != nil {
		return ctx, false, err
	}

	if _, err := request.installReleases(ctx, rows); err != nil {
		return ctx, false, err
	}

	return request.initialize(ctx, lockPath, current, record)
}

func (request *providerPreparation) initialize(
	ctx context.Context,
	lockPath string,
	current providerLockFile,
	record providerPlanRecord,
) (context.Context, bool, error) {
	if err := writeProviderFile(lockPath, record.Lock); err != nil {
		return ctx, false, err
	}

	explicit := tofuargs.Subcommand(request.Args) == "init"
	args := request.Args
	if !explicit {
		args = providerVariableArguments([]string{"init", "-input=false", "-no-color"}, args)
		if record.path != "" {
			args = append(args, "-lockfile=readonly")
		}
	}

	if err := request.Run(ctx, args, request.Environment); err != nil {
		return ctx, false, restoreProviderFile(lockPath, current, err)
	}

	lock, err := readProviderLock(lockPath)
	if err != nil || !lock.exists {
		return ctx, false, restoreProviderFile(
			lockPath,
			current,
			errors.Join(
				err,
				errors.New("OpenTofu initialization did not produce a runtime provider lock"),
			),
		)
	}

	record.Lock = lock.data
	if _, err := record.rows(request.Releases); err != nil {
		return ctx, false, restoreProviderFile(
			lockPath,
			current,
			fmt.Errorf("verify initialized provider selections: %w", err),
		)
	}

	if request.Installed {
		if err := writeProviderFile(request.installedLockPath(), lock.data); err != nil {
			return ctx, false, err
		}
	}

	return context.WithValue(ctx, providerPlanKey{}, record), explicit, nil
}

func (request *providerPreparation) mirrorLocations() (providersInstallOptions, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return providersInstallOptions{}, fmt.Errorf("find the provider release cache: %w", err)
	}

	base := filepath.Join(cache, "configsctl", "provider-releases")
	mirror := filepath.Join(base, "mirror")
	if request.Mirror != nil {
		if *request.Mirror == "" {
			return providersInstallOptions{}, errors.New(
				"tofu.provider_mirror must contain a directory path when declared",
			)
		}

		mirror, err = filepath.Abs(*request.Mirror)
		if err != nil {
			return providersInstallOptions{}, fmt.Errorf("resolve tofu.provider_mirror: %w", err)
		}
	}

	return providersInstallOptions{
		pinFile:    "",
		mirrorDir:  mirror,
		archiveDir: filepath.Join(base, "archives"),
	}, nil
}

func (request *providerPreparation) installReleases(
	ctx context.Context,
	rows []pinRow,
) (string, error) {
	options, err := request.mirrorLocations()
	if err != nil {
		return "", err
	}

	if len(rows) != 0 {
		if err := os.MkdirAll(filepath.Dir(options.archiveDir), providerDirectoryMode); err != nil {
			return "", fmt.Errorf("create the provider release cache: %w", err)
		}

		if err := installProviderRows(ctx, options, rows); err != nil {
			return "", err
		}
	}

	return options.mirrorDir, request.configureMirror()
}

func (request *providerPreparation) configureMirror() error {
	options, err := request.mirrorLocations()
	if err != nil {
		return err
	}

	configuration, err := CLIConfig(options.mirrorDir)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errNoProviderSources) {
		return nil
	}

	if err != nil {
		return err
	}

	request.configuration = configuration
	request.Environment = providerInstallationEnvironment(request.Environment, configuration)

	return nil
}
