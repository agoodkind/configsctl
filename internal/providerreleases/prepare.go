package providerreleases

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"goodkind.io/configsctl/internal/tofuargs"
)

// Request supplies the verified configuration root and its OpenTofu invocation.
type Request struct {
	Releases     map[string]string
	Mirror       *string
	Workspace    string
	Root         string
	Args         []string
	Environment  []string
	SavedPlan    string
	Installed    bool
	Run          func(context.Context, []string, []string) error
	CheckModules func(context.Context, []string, []string) error
}

// Prepared contains the updated OpenTofu environment and workspace lease.
type Prepared struct {
	Environment   []string
	Configuration string
	Release       func()
	Initialized   bool
}

type providerPreparation struct {
	Request

	configuration string
}

var (
	errProviderSourceOverride = errors.New(
		"select source through configsctl tofu <workspace> when using tofu.provider_releases",
	)
	errProviderUpgrade = errors.New(
		"remove -upgrade from init to preserve third-party provider selections",
	)
	errProviderLockMissing = errors.New(
		"OpenTofu initialization did not produce a runtime provider lock",
	)
	errProviderLockChanged = errors.New(
		"OpenTofu initialization changed the saved plan provider lock. Regenerate the saved plan",
	)
	errInstalledProviderCache = errors.New(
		"set the user cache directory outside the installed source before selecting providers",
	)
	errReadonlyProviderLock = errors.New(
		"init would change the runtime provider lock. Run init without -lockfile=readonly first",
	)
)

// Prepare selects providers and initializes OpenTofu under the workspace lease.
//
// The caller passes the verified root and the complete OpenTofu environment.
//
// Example:
//
//	ctx, prepared, err := Prepare(ctx, input)
//	if err != nil {
//		return err
//	}
//	defer prepared.Release()
func Prepare(ctx context.Context, input Request) (context.Context, Prepared, error) {
	if len(input.Releases) == 0 {
		return ctx, Prepared{
			Environment:   input.Environment,
			Configuration: "",
			Release:       func() {},
			Initialized:   false,
		}, nil
	}

	release, err := leaseProviderWorkspace(input.Workspace)
	if err != nil {
		return ctx, Prepared{}, err
	}

	request := providerPreparation{Request: input, configuration: ""}
	prepared, initialized, err := request.prepare(ctx)
	if err != nil {
		release()

		return ctx, Prepared{}, err
	}

	return prepared, Prepared{
		Environment:   request.Environment,
		Configuration: request.configuration,
		Release:       release,
		Initialized:   initialized,
	}, nil
}

// ChangesLock reports whether an invocation needs provider preparation.
//
// Help and inspection commands use the provider installation already present.
//
// Example:
//
//	fmt.Println(ChangesLock([]string{"plan"})) // true
func ChangesLock(args []string) bool {
	if tofuargs.BooleanArgument(args, "help", false) || tofuargs.BooleanArgument(args, "h", false) {
		return false
	}

	command := tofuargs.Subcommand(args)

	return command == tofuInit || command == tofuargs.Plan || command == tofuargs.Apply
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

	runtime := current
	if persistent.exists {
		runtime = persistent
	}

	if request.SavedPlan != "" {
		return request.restorePlan(
			ctx,
			workspacePath(request.Workspace, request.SavedPlan),
			lockPath,
			current,
			seed.exists,
		)
	}

	return request.selectReleases(ctx, lockPath, current, runtime, seed)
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
			slog.Error(
				"providers.source_override_refused",
				"option",
				option,
				"err",
				errProviderSourceOverride,
			)

			return fmt.Errorf("remove -%s: %w", option, errProviderSourceOverride)
		}
	}

	return nil
}

func (request *providerPreparation) installedLock(
	current providerLockFile,
) (providerLockFile, error) {
	if !request.Installed || current.exists {
		return providerLockFile{data: nil, exists: false}, nil
	}

	return readProviderLock(request.installedLockPath())
}

func (request *providerPreparation) installedLockPath() string {
	return filepath.Join(
		providerDataDirectory(request.Root, request.Environment),
		"configsctl.providers.lock.hcl",
	)
}

func (request *providerPreparation) selectReleases(
	ctx context.Context,
	lockPath string,
	current providerLockFile,
	runtime providerLockFile,
	seed providerLockFile,
) (context.Context, bool, error) {
	requirements, err := requiredReleaseSources(ctx, *request)
	if err != nil {
		return ctx, false, err
	}

	if len(requirements.sources) == 0 && !seed.exists {
		return ctx, false, request.configureMirror()
	}

	if !request.readonlyInit() {
		if err := requireWritableProviderLock(
			ctx,
			request.Workspace,
			request.Installed,
			current,
		); err != nil {
			return ctx, false, err
		}
	}

	if tofuargs.Subcommand(request.Args) == tofuInit &&
		tofuargs.BooleanArgument(request.Args, "upgrade", false) {
		return ctx, false, errProviderUpgrade
	}

	if requirements.bootstrap && request.readonlyInit() {
		lock, err := providerLockDocument(runtime.data)
		if err != nil {
			return ctx, false, err
		}

		selections := providerLockSelections(lock)
		requirements.sources = slices.DeleteFunc(
			requirements.sources,
			func(source string) bool {
				return selections[source] == ""
			},
		)
	}

	record := providerPlanRecord{
		Releases:   nil,
		Lock:       nil,
		PlanSHA256: "",
		path:       "",
		bootstrap:  requirements.bootstrap,
	}
	rows, err := request.discoverReleases(ctx, requirements.sources, &record)
	if err != nil {
		return ctx, false, err
	}

	mirror, err := request.installReleases(ctx, rows)
	if err != nil {
		return ctx, false, err
	}

	record.Lock, err = seedProviderLock(seed, runtime, request.Releases, rows, mirror)
	if err != nil {
		return ctx, false, err
	}

	if request.readonlyInit() {
		return request.initializeReadonly(ctx, lockPath, current, runtime, record.Lock)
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
		requirements, sourceErr := requiredReleaseSources(ctx, *request)
		if sourceErr != nil {
			return ctx, false, sourceErr
		}

		if len(requirements.sources) == 0 {
			return ctx, false, request.configureMirror()
		}
	}

	if err != nil {
		slog.Error("providers.plan_record_read_failed", "err", err)

		return ctx, false, fmt.Errorf(
			"regenerate the saved plan with configsctl tofu plan; its provider record is unavailable or invalid: %w",
			err,
		)
	}

	rows, err := record.rows(request.Releases)
	if err != nil {
		slog.Error("providers.plan_record_invalid", "err", err)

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

	explicit := tofuargs.Subcommand(request.Args) == tofuInit
	args := request.Args
	if !explicit {
		args = providerVariableArguments([]string{tofuInit, "-input=false", noColorOption}, args)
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
			errors.Join(err, errProviderLockMissing),
		)
	}

	if record.path != "" && !bytes.Equal(record.Lock, lock.data) {
		return ctx, false, restoreProviderFile(lockPath, current, errProviderLockChanged)
	}

	record.Lock = lock.data
	if record.bootstrap {
		if err := record.removeUnusedReleases(); err != nil {
			return ctx, false, restoreProviderFile(lockPath, current, err)
		}
	}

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

func (request *providerPreparation) initializeReadonly(
	ctx context.Context,
	lockPath string,
	current providerLockFile,
	runtime providerLockFile,
	wanted []byte,
) (context.Context, bool, error) {
	if !runtime.exists {
		return ctx, false, errReadonlyProviderLock
	}

	matches, err := sameProviderSelections(runtime.data, wanted)
	if err != nil {
		return ctx, false, err
	}

	if !matches {
		return ctx, false, errReadonlyProviderLock
	}

	if request.Installed && !current.exists {
		if err := writeProviderFile(lockPath, runtime.data); err != nil {
			return ctx, false, err
		}
	}

	return ctx, true, request.Run(ctx, request.Args, request.Environment)
}

func (request *providerPreparation) readonlyInit() bool {
	return tofuargs.Subcommand(request.Args) == tofuInit &&
		providerOption(request.Args, "lockfile") == "readonly"
}

func (request *providerPreparation) mirrorLocations() (providersInstallOptions, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		slog.Error("providers.release_cache_location_failed", "err", err)

		return providersInstallOptions{}, fmt.Errorf("find the provider release cache: %w", err)
	}

	base := filepath.Join(cache, "configsctl", "provider-releases")
	mirror := filepath.Join(base, "mirror")
	if request.Installed {
		if err := requireExternalCache(base); err != nil {
			return providersInstallOptions{}, err
		}
	} else if request.Mirror != nil {
		if *request.Mirror == "" {
			return providersInstallOptions{}, errProviderMirrorEmpty
		}

		mirror, err = filepath.Abs(*request.Mirror)
		if err != nil {
			slog.Error("providers.release_mirror_location_failed", "err", err)

			return providersInstallOptions{}, fmt.Errorf("resolve tofu.provider_mirror: %w", err)
		}
	}

	return providersInstallOptions{
		pinFile:    "",
		mirrorDir:  mirror,
		archiveDir: filepath.Join(base, "archives"),
	}, nil
}

func requireExternalCache(cache string) error {
	root, err := os.Getwd()
	if err != nil {
		slog.Error("providers.installed_directory_failed", "err", err)

		return fmt.Errorf("resolve the installed source directory: %w", err)
	}

	if relative, err := filepath.Rel(root, cache); err != nil || filepath.IsLocal(relative) {
		return errInstalledProviderCache
	}

	return nil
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
			slog.Error("providers.release_cache_create_failed", "err", err)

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

	primary, err := readOptionalMirror(options.mirrorDir)
	if err != nil {
		return err
	}

	if request.Installed || request.Mirror == nil {
		primary.sources = slices.DeleteFunc(
			primary.sources,
			func(source string) bool {
				_, configured := request.Releases[source]

				return !configured
			},
		)
	}

	secondary, err := request.installedMirror(primary)
	if err != nil {
		return err
	}

	if len(primary.sources)+len(secondary.sources) == 0 {
		return nil
	}

	configuration, err := cacheMirrorConfiguration(primary, secondary)
	if err != nil {
		return err
	}

	request.configuration = configuration
	request.Environment = providerInstallationEnvironment(request.Environment, configuration)

	return nil
}

func (request *providerPreparation) installedMirror(
	primary providerMirror,
) (providerMirror, error) {
	if !request.Installed || request.Mirror == nil {
		return providerMirror{directory: "", sources: nil}, nil
	}

	if *request.Mirror == "" {
		return providerMirror{}, errProviderMirrorEmpty
	}

	directory, err := filepath.Abs(*request.Mirror)
	if err != nil {
		slog.Error("providers.installed_mirror_location_failed", "err", err)

		return providerMirror{}, fmt.Errorf("resolve the installed provider mirror: %w", err)
	}

	secondary, err := readOptionalMirror(directory)
	if err != nil {
		return providerMirror{}, err
	}

	secondary.sources = slices.DeleteFunc(
		secondary.sources,
		func(source string) bool {
			return slices.Contains(primary.sources, source)
		},
	)

	return secondary, nil
}
