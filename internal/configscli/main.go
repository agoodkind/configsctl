// Package configscli runs OpenTofu and manages referenced 1Password secrets.
package configscli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"goodkind.io/configsctl/internal/cli"
	"goodkind.io/configsctl/internal/entry"
	"goodkind.io/configsctl/internal/lint"
	"goodkind.io/configsctl/internal/providerreleases"
	"goodkind.io/configsctl/internal/redact"
	"goodkind.io/configsctl/internal/tofuargs"
	"goodkind.io/configsctl/internal/tofurun"
	"goodkind.io/configsctl/internal/tofusecrets"
	"goodkind.io/configsctl/internal/vault"
	"goodkind.io/configsctl/internal/version"
)

// defaultVaultFile is the vault path relative to the repository root, which is
// the working directory the binary runs from.
const defaultVaultFile = vault.File

const (
	commandLint = "lint"
	commandLock = "lock"
)

// Run dispatches command arguments.
//
// Supply the complete process argument slice. Callers log sanitized returned
// errors and select an exit status.
//
// Example:
//
//	Run(os.Args)
func Run(args []string) error {
	_, err := cli.Run[*exitCodeError](args, run)
	return redactCommandError(err, tokenPatterns())
}

// ExitCode returns a child process status or the general failure status.
//
// A caller uses the status only after Run returns an error.
//
// Example:
//
//	os.Exit(ExitCode(err))
func ExitCode(err error) int {
	if exited, ok := errors.AsType[*exitCodeError](err); ok {
		return exited.code
	}

	return 1
}

// cmdEnv carries process-wide state a subcommand may need. Deploy uses the
// secret patterns to build a redactor over its own log file, which sits outside
// the stdout and stderr redactors installed for the process.
type cmdEnv struct {
	secrets        []redact.Pattern
	snapshot       *vault.Snapshot
	runtimeSecrets *tofusecrets.Environment
}

// handlers dispatches a subcommand name to its implementation.
var handlers = map[string]func(cmdEnv, []string) error{
	commandLint:      runLint,
	"keys":           runKeys,
	"secret":         runSecret,
	"set-secrets":    runSetSecrets,
	"rename-secret":  runRenameSecret,
	"delete-secrets": runDeleteSecrets,
	"tofu":           runTofu,
	"migrate-state":  runStateMigration,
	"version":        runVersion,
	"gate":           runGate,
	"gate-finish":    runGateFinish,
	commandLock:      runLock,
}

// runVersion prints the link-time build identity and the hash of the running
// binary as one line.
func runVersion(_ cmdEnv, _ []string) error {
	fmt.Fprintln(os.Stdout, version.BuildVersionString())
	return nil
}

func run(args []string) error {
	patterns := tokenPatterns()
	err := runCommand(args, &patterns)

	return redactCommandError(err, patterns)
}

func runCommand(args []string, finalPatterns *[]redact.Pattern) error {
	restoreToken, err := installRedaction(*finalPatterns)
	if err != nil {
		return err
	}
	defer restoreToken()

	if len(args) == 0 {
		return errors.New("usage: configsctl <command>")
	}

	command := args[0]
	if command == "fmt" {
		err := entry.Format(
			args[1:],
			func() (string, error) {
				loaded, err := loadNativeSettings(settingsFile)
				return loaded.Tofu.WorkspacesDir, err
			},
			func(ctx context.Context, directory string, arguments, environment []string) error {
				return executeTofu(
					ctx,
					cmdEnv{secrets: nil, snapshot: nil, runtimeSecrets: nil},
					directory,
					arguments,
					arguments,
					environment,
				)
			},
		)
		if err != nil {
			slog.Error("OpenTofu formatting failed", "err", err)
			return fmt.Errorf("format OpenTofu sources: %w", err)
		}

		return nil
	}

	if command == "host-lock" {
		return runHostLockServer(args[1:])
	}

	if command == "ci" {
		return runCI(args[1:])
	}

	if command == "providers" {
		return runProviders(args[1:])
	}

	handler, ok := handlers[command]
	if !ok {
		return fmt.Errorf("unknown command: %q", command)
	}

	if command == "version" || command == commandLint || command == commandLock ||
		command == "gate" ||
		command == "gate-finish" {
		return handler(cmdEnv{secrets: nil, snapshot: nil, runtimeSecrets: nil}, args[1:])
	}

	env, err := loadCommandSecrets(command, finalPatterns)
	if err != nil {
		return err
	}

	restore, err := installRedaction(env.secrets)
	if err != nil {
		return err
	}
	defer restore()

	return handler(env, args[1:])
}

func loadCommandSecrets(command string, finalPatterns *[]redact.Pattern) (cmdEnv, error) {
	var env cmdEnv
	runtimeSecrets, err := tofusecrets.ReadEnvironment(command)
	if err != nil {
		slog.Error("OpenTofu secret input selection failed", "err", err)
		return env, fmt.Errorf("select OpenTofu secret inputs: %w", err)
	}

	var patterns []redact.Pattern
	var snapshot *vault.Snapshot
	var loadErr error
	if runtimeSecrets != nil {
		patterns = runtimeSecrets.Patterns()
		*finalPatterns = append(*finalPatterns, patterns...)
	} else {
		patterns, snapshot, loadErr = loadSecretPatterns()
	}

	if snapshot != nil {
		*finalPatterns = append(*finalPatterns, snapshot.Patterns()...)
	}

	if loadErr != nil {
		var short *shortSecretError
		isShort := errors.As(loadErr, &short)
		switch {
		case isShort && command == "set-secrets":
			patterns = []redact.Pattern{
				{
					Value: []byte(os.Getenv(vault.ServiceAccountEnvironment)),
					Label: vault.ServiceAccountEnvironment,
				},
			}
		case isShort:
			fmt.Fprintf(
				os.Stderr,
				"configsctl: refusing to run: vault key %q has a value shorter than %d characters; rotate it via 'configsctl set-secrets'\n",
				short.key,
				redact.MinLen,
			)

			return env, short
		default:
			return env, loadErr
		}
	}

	env = cmdEnv{secrets: patterns, snapshot: snapshot, runtimeSecrets: runtimeSecrets}

	return env, nil
}

func runLint(_ cmdEnv, paths []string) error {
	if len(paths) > 0 && paths[0] == lintBaseFlag {
		return runLintHygiene(paths)
	}

	if len(paths) == 0 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		loaded, err := loadNativeSettings(settingsFile)
		if err != nil {
			return err
		}

		return runNativeLint(ctx, loaded.Tofu)
	}

	findings, divergences, err := lint.Run(paths)
	if err != nil {
		slog.Error("lint failed", "err", err)
		return fmt.Errorf("lint failed: %w", err)
	}

	for _, finding := range findings {
		fmt.Fprintln(os.Stdout, finding)
	}

	for _, divergence := range divergences {
		fmt.Fprintln(os.Stderr, divergence)
	}

	if len(findings) > 0 {
		return fmt.Errorf("%d input-default violation(s)", len(findings))
	}

	return nil
}

func runKeys(_ cmdEnv, args []string) error {
	serviceToken, err := serviceAccountToken()
	if err != nil {
		return err
	}

	if len(args) > 0 && args[0] == "--fingerprint" {
		details, err := vault.KeyDetails(defaultVaultFile, serviceToken)
		if err != nil {
			return errors.New("list vault key details failed")
		}

		printKeyDetails(details)

		return nil
	}

	keys, err := vault.Keys(defaultVaultFile, serviceToken)
	if err != nil {
		return errors.New("list vault keys failed")
	}

	for _, key := range keys {
		fmt.Fprintln(os.Stdout, key)
	}

	return nil
}

// printKeyDetails writes each key's name, value byte length, and keyed
// fingerprint in aligned columns. It prints no secret values.
func printKeyDetails(details []vault.KeyDetail) {
	nameWidth := len("NAME")

	for _, detail := range details {
		nameWidth = max(nameWidth, len(detail.Name))
	}

	fmt.Fprintf(os.Stdout, "%-*s  %6s  %s\n", nameWidth, "NAME", "LENGTH", "FP")

	for _, detail := range details {
		fmt.Fprintf(
			os.Stdout,
			"%-*s  %6d  %s\n",
			nameWidth,
			detail.Name,
			detail.Length,
			detail.Fingerprint,
		)
	}
}

func runSecret(_ cmdEnv, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: configsctl secret <key>")
	}

	serviceToken, err := serviceAccountToken()
	if err != nil {
		return err
	}

	value, err := vault.Secret(args[0], defaultVaultFile, serviceToken)
	if err != nil {
		return fmt.Errorf("read vault secret %q", args[0])
	}

	dir, path, err := writeSecretFile(value)
	if err != nil {
		return err
	}

	fmt.Fprintf(os.Stdout, "Secret %q written to: %s\n", args[0], path)
	fmt.Fprintln(os.Stdout, "WARNING: this file holds the secret in plaintext on disk.")
	fmt.Fprintln(os.Stdout, "Do not cat, paste, log, or commit it. Delete it after use:")
	fmt.Fprintf(os.Stdout, "  rm -rf %s\n", dir)

	return nil
}

// writeSecretFile creates a 0700 temp dir and writes value to a file inside it
// via [os.CreateTemp], which owns the path and creates the file at 0600. Writing
// through the returned handle keeps the filesystem path entirely tool-owned. It
// returns the dir (for the operator's cleanup line) and the file path.
func writeSecretFile(value string) (dir, path string, err error) {
	dir, err = os.MkdirTemp("", "configs-secret-*")
	if err != nil {
		slog.Error("create secret temp dir failed", "err", err)
		return "", "", fmt.Errorf("create secret temp dir: %w", err)
	}

	if err = os.Chmod(dir, 0o700); err != nil {
		slog.Error("chmod secret temp dir failed", "err", err)
		return "", "", fmt.Errorf("chmod secret temp dir: %w", err)
	}

	f, err := os.CreateTemp(dir, "secret-*")
	if err != nil {
		slog.Error("create secret file failed", "err", err)
		return "", "", fmt.Errorf("create secret file: %w", err)
	}

	if _, err = f.WriteString(value); err != nil {
		_ = f.Close()
		slog.Error("write secret file failed", "err", err)

		return "", "", fmt.Errorf("write secret file: %w", err)
	}

	if err = f.Close(); err != nil {
		slog.Error("close secret file failed", "err", err)
		return "", "", fmt.Errorf("close secret file: %w", err)
	}

	return dir, f.Name(), nil
}

func runSetSecrets(_ cmdEnv, _ []string) error {
	serviceToken, err := serviceAccountToken()
	if err != nil {
		return err
	}

	stdin, err := io.ReadAll(os.Stdin)
	if err != nil {
		return errors.New("read stdin failed")
	}

	added, updated, err := vault.SetSecrets(string(stdin), defaultVaultFile, serviceToken)
	if err != nil {
		slog.Error("secrets.update.failed", "err", err)
		return fmt.Errorf("update 1Password fields: %w", err)
	}

	if len(added) > 0 {
		fmt.Fprintf(os.Stdout, "added: %s\n", strings.Join(added, ", "))
	}

	if len(updated) > 0 {
		fmt.Fprintf(os.Stdout, "updated: %s\n", strings.Join(updated, ", "))
	}

	return nil
}

const tofuUsage = "usage: configsctl tofu [<workspace>] <tofu args...>"

func runProviders(args []string) error {
	if err := providerreleases.InstallPinned(args); err != nil {
		slog.Error("providers.install_failed", "err", err)

		return fmt.Errorf("install pinned providers: %w", err)
	}

	return nil
}

func runTofu(env cmdEnv, args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = vault.WithSnapshot(ctx, env.snapshot)
	if len(args) == 0 {
		return errors.New(tofuUsage)
	}

	ctx, cleanupSource, err := prepareInstalledTofuSource(ctx, env.runtimeSecrets == nil)
	if err != nil {
		return err
	}
	defer cleanupSource()

	return runTofuWithSource(ctx, env, args)
}

func runTofuWithSource(ctx context.Context, env cmdEnv, args []string) error {
	var serviceToken string
	if env.runtimeSecrets == nil {
		var err error
		serviceToken, err = serviceAccountToken()
		if err != nil {
			return err
		}
	}

	loaded, workspaceDir, tofuArgs, err := loadTofuWorkspace(ctx, args, env.runtimeSecrets)
	if err != nil {
		return err
	}

	safeArgs, childEnv, err := prepareTofuInvocation(
		ctx,
		loaded.Tofu,
		workspaceDir,
		serviceToken,
		tofuArgs,
	)
	if err != nil {
		return err
	}

	env, restoreOperator, err := registerOperatorRedaction(
		env,
		loaded.Tofu,
		workspaceDir,
		safeArgs,
		childEnv,
	)
	if err != nil {
		return err
	}
	defer restoreOperator()
	credential, configured := loaded.Tofu.Credentials[tofuWorkspaceKey(workspaceDir)]
	usesCredential := configured && credentialCommand(safeArgs)
	if err := requireExplicitLockPath(loaded.Tofu, workspaceDir, safeArgs); err != nil {
		return err
	}

	if err := requireMergedTofuSource(ctx, workspaceDir, safeArgs, usesCredential); err != nil {
		return err
	}

	if handled, helpErr := runEndpointHelp(
		ctx,
		env,
		loaded.Tofu,
		workspaceDir,
		safeArgs,
		childEnv,
	); handled {
		return helpErr
	}

	releaseMigration, err := leaseTofuMigration(safeArgs, usesCredential)
	if err != nil {
		return err
	}
	defer releaseMigration()
	slog.Info("tofu run", "dir", workspaceDir, "args", strings.Join(safeArgs, " "))
	requiredHosts, err := requiredCredentialHosts(
		credential,
		usesCredential,
		sourceExecutionPath(ctx, workspaceDir),
		childEnv,
	)
	if err != nil {
		return err
	}

	request := tofuLockRequest{
		workspaceDir:          workspaceDir,
		env:                   childEnv,
		args:                  safeArgs,
		lockTargets:           loaded.Tofu.LockTargets,
		requiredHosts:         requiredHosts,
		independentWorkspaces: true,
		guestModule:           loaded.Tofu.lockGuestModule(workspaceDir),
	}

	return dispatchPreparedTofu(ctx, env, loaded.Tofu, request, serviceToken)
}

func dispatchPreparedTofu(
	ctx context.Context,
	env cmdEnv,
	settings tofuSettings,
	request tofuLockRequest,
	serviceToken string,
) error {
	workspaceDir, args := request.workspaceDir, request.args
	ctx, prepared, err := providerreleases.Prepare(
		ctx,
		providerreleases.Request{
			Releases:    settings.ProviderReleases,
			Mirror:      settings.ProviderMirror,
			Workspace:   workspaceDir,
			Root:        sourceExecutionPath(ctx, workspaceDir),
			Args:        args,
			Environment: request.env,
			SavedPlan:   savedPlanCandidate(args),
			Installed:   installedSourceFrom(ctx) != nil,
			CheckModules: func(ctx context.Context, args, environment []string) error {
				return requireInstalledModuleCache(
					ctx,
					workspaceDir,
					environmentValue(environment, "TF_DATA_DIR"),
					args,
				)
			},
			Run: func(ctx context.Context, args, environment []string) error {
				return executeTofu(ctx, env, workspaceDir, args, args, environment)
			},
		},
	)
	if err != nil {
		slog.Error("tofu.providers_preparation_failed", "err", err)

		return fmt.Errorf("prepare OpenTofu providers: %w", err)
	}
	defer prepared.Release()
	if prepared.Initialized {
		return nil
	}

	request.env = prepared.Environment
	settings.providerConfig = prepared.Configuration
	usesCredential := len(request.requiredHosts) != 0
	if usesCredential {
		if err := requireInstalledModuleCache(
			ctx,
			workspaceDir,
			environmentValue(request.env, "TF_DATA_DIR"),
			args,
		); err != nil {
			return err
		}
	}

	if tofuMutates(args) {
		return runIndependentMutation(ctx, env, settings, request, serviceToken)
	}

	credential := settings.Credentials[tofuWorkspaceKey(workspaceDir)]

	return runReadOnlyTofu(ctx, env, settings, request, credential, usesCredential, serviceToken)
}

func runReadOnlyTofu(
	ctx context.Context,
	env cmdEnv,
	settings tofuSettings,
	request tofuLockRequest,
	credential tofuCredentialSettings,
	usesCredential bool,
	serviceToken string,
) error {
	var err error
	workspaceDir, safeArgs, childEnv := request.workspaceDir, request.args, request.env
	commandArgs := safeArgs
	release := func() {}
	if usesCredential {
		ctx, release, err = lockCredentialHost(
			ctx,
			credential.LockHost,
			settings.LockTargets[tofuWorkspaceKey(workspaceDir)],
		)
	}

	if err != nil {
		return err
	}

	defer release()
	if err := requireCurrentInstalledSource(ctx, workspaceDir); err != nil {
		return err
	}

	if usesCredential {
		rotatorPassword, err := settings.runtimeSecrets.ReadCredential(
			ctx,
			credential.Dell.RotatorPasswordKey,
			defaultVaultFile,
			serviceToken,
		)
		if err != nil {
			slog.Error("tofu.credential.vault_failed", "err", err)
			return fmt.Errorf("read rotator credential: %w", err)
		}

		var patterns []redact.Pattern
		childEnv, patterns, err = credential.prepare(ctx, workspaceDir, rotatorPassword, childEnv)
		if err != nil {
			return err
		}

		env.secrets = append(env.secrets, patterns...)
		restore, err := installRedaction(patterns)
		if err != nil {
			return err
		}
		defer restore()
	}

	return executeTofu(ctx, env, workspaceDir, safeArgs, commandArgs, childEnv)
}

func executeTofu(
	ctx context.Context,
	env cmdEnv,
	workspaceDir string,
	safeArgs []string,
	commandArgs []string,
	childEnv []string,
) error {
	if err := requireInstalledModuleCache(
		ctx,
		workspaceDir,
		environmentValue(childEnv, "TF_DATA_DIR"),
		commandArgs,
	); err != nil {
		return err
	}

	planPath := tofuPlanOutput(commandArgs)
	var source tofuPlanSource
	if planPath != "" {
		var err error
		source, err = inspectTofuPlanSource(ctx, workspaceDir)
		if err != nil {
			return err
		}
	}

	request := tofurun.Request{
		Root:        sourceExecutionPath(ctx, workspaceDir),
		Args:        commandArgs,
		Environment: childEnv,
		DisplayArgs: safeArgs,
		Patterns:    env.secrets,
	}
	result, err := tofurun.Run(ctx, request)
	if errors.Is(err, tofurun.ErrIncomplete) {
		return tofuFailure(ctx, err, result.LogPath)
	}

	if err == nil && planPath != "" &&
		(result.ExitCode == 0 || result.ExitCode == tofuPendingExitCode) {
		if err := recordTofuPlanSource(
			ctx,
			workspaceDir,
			workspacePath(workspaceDir, planPath),
			source,
		); err != nil {
			return err
		}

		if err := providerreleases.RecordPlan(
			ctx,
			workspacePath(workspaceDir, planPath),
		); err != nil {
			slog.Error("tofu.providers_plan_record_failed", "err", err)

			return fmt.Errorf("record the saved OpenTofu plan providers: %w", err)
		}
	}

	pendingPlan := tofuargs.Subcommand(commandArgs) == tofuargs.Plan &&
		tofuargs.Subcommand(safeArgs) != tofuargs.Plan && result.ExitCode == tofuPendingExitCode
	if result.ExitCode != 0 && !pendingPlan {
		return tofuFailure(ctx, &exitCodeError{code: result.ExitCode}, result.LogPath)
	}

	if err != nil {
		slog.Error("tofu.run_failed", "workspace", workspaceDir, "err", err)
		return fmt.Errorf("run OpenTofu in %s: %w", workspaceDir, err)
	}

	if pendingPlan {
		return &exitCodeError{code: tofuPendingExitCode}
	}

	return nil
}

const tofuCrashExitCode = 11

func tofuFailure(ctx context.Context, runErr error, logPath string) error {
	cause := context.Cause(ctx)
	var exitErr *exitCodeError
	exited := errors.As(runErr, &exitErr)
	if cause == nil && exited && exitErr.code == tofuCrashExitCode {
		return tofuCrashError(runErr, logPath)
	}

	slog.Error("tofu command failed", "err", runErr)
	if logPath != "" {
		fmt.Fprintf(os.Stderr, "The tofu output is in %s\n", logPath)
	}

	if cause != nil {
		return fmt.Errorf("tofu stopped: %w", cause)
	}

	if exited {
		return exitErr
	}

	return errors.New("tofu failed")
}

func tofuCrashError(runErr error, logPath string) error {
	crash := &exitCodeError{code: tofuCrashExitCode}
	if logPath == "" {
		slog.Error("tofu.crashed", "exit_code", tofuCrashExitCode, "err", runErr)
		return fmt.Errorf("OpenTofu crashed: %w", crash)
	}

	slog.Error("tofu.crashed", "exit_code", tofuCrashExitCode, "log", logPath, "err", runErr)

	return fmt.Errorf("OpenTofu crashed; the tofu output is in %s: %w", logPath, crash)
}

// exitCodeError carries a child process exit status to main, which exits with
// the same code. Tofu distinguishes status 2 (pending changes under
// -detailed-exitcode) from status 1 (error), and that distinction survives.
type exitCodeError struct{ code int }

func (e *exitCodeError) Error() string {
	return fmt.Sprintf("tofu exited with status %d", e.code)
}

// tofuArgPattern accepts printable characters only. Arguments go to tofu as
// an argv vector, never through a shell, so this exists to reject control
// characters and to give the taint analysis a validation boundary.
var tofuArgPattern = regexp.MustCompile(`^[\x20-\x7E]+$`)

// sanitizeTofuArgs validates each argument and returns the validated copies.
func sanitizeTofuArgs(args []string) ([]string, error) {
	safe := make([]string, 0, len(args))
	for _, arg := range args {
		match := tofuArgPattern.FindString(arg)
		if match != arg {
			return nil, fmt.Errorf("tofu argument %q contains non-printable characters", arg)
		}

		safe = append(safe, match)
	}

	return safe, nil
}

func runRenameSecret(_ cmdEnv, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: configsctl rename-secret <old-key> <new-key>")
	}

	serviceToken, err := serviceAccountToken()
	if err != nil {
		return err
	}

	if err := vault.RenameSecret(args[0], args[1], defaultVaultFile, serviceToken); err != nil {
		slog.Error("vault secret rename failed", "old", args[0], "new", args[1], "err", err)
		return fmt.Errorf("rename vault secret %q to %q: %w", args[0], args[1], err)
	}

	fmt.Fprintf(os.Stdout, "renamed: %s -> %s\n", args[0], args[1])

	return nil
}

func runDeleteSecrets(_ cmdEnv, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: configsctl delete-secrets <key> [<key>]")
	}

	serviceToken, err := serviceAccountToken()
	if err != nil {
		return err
	}

	if err := vault.DeleteSecrets(args, defaultVaultFile, serviceToken); err != nil {
		slog.Error("vault secret delete failed", "keys", strings.Join(args, " "), "err", err)
		return fmt.Errorf("delete vault secrets: %w", err)
	}

	fmt.Fprintf(os.Stdout, "deleted: %s\n", strings.Join(args, ", "))

	return nil
}

func serviceAccountToken() (string, error) {
	token, err := vault.Token()
	if err != nil {
		slog.Error("secrets.authentication.missing", "err", err)
		return "", fmt.Errorf("read service account authentication: %w", err)
	}

	return token, nil
}

// shortSecretError marks a fail-closed validation failure. It names the key,
// never the value.
type shortSecretError struct{ key string }

func (e *shortSecretError) Error() string {
	return fmt.Sprintf("vault key %q value shorter than %d chars", e.key, redact.MinLen)
}

// loadSecretPatterns resolves manifest values and rejects short secrets.
func loadSecretPatterns() ([]redact.Pattern, *vault.Snapshot, error) {
	serviceToken, err := serviceAccountToken()
	if err != nil {
		return nil, nil, err
	}

	snapshot, err := vault.LoadSnapshot(context.Background(), defaultVaultFile, serviceToken)
	if err != nil {
		slog.Error("vault values load failed", "err", err)
		return nil, nil, fmt.Errorf("load vault values: %w", err)
	}

	patterns := snapshot.Patterns()

	if badKey, ok := redact.Validate(patterns); !ok {
		return nil, snapshot, &shortSecretError{key: badKey}
	}

	return patterns, snapshot, nil
}

// lockedWriter serializes writes to dst using mu.
type lockedWriter struct {
	mu  *sync.Mutex
	dst io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.dst.Write(p)
	if err != nil {
		return n, fmt.Errorf("locked write: %w", err)
	}

	return n, nil
}

// installRedaction filters [os.Stdout] and [os.Stderr] and returns a function
// that restores their original descriptors after both redactors finish.
func installRedaction(patterns []redact.Pattern) (func(), error) {
	realStdout, realStderr := os.Stdout, os.Stderr
	realLogOutput := log.Writer()
	if len(patterns) == 0 {
		return func() {}, nil
	}

	outR, outW, err := os.Pipe()
	if err != nil {
		slog.Error("stdout pipe failed", "err", err)
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}

	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		slog.Error("stderr pipe failed", "err", err)

		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	drain := func(src *os.File, dst *os.File) {
		defer wg.Done()
		w := redact.New(&lockedWriter{mu: &mu, dst: dst}, patterns)
		_, _ = io.Copy(w, src)
		_ = w.Close()
	}
	launch := func(src *os.File, dst *os.File) {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("redaction drain panicked", "err", fmt.Errorf("%v", r))
				}
			}()
			drain(src, dst)
		}()
	}
	wg.Add(2)
	launch(outR, realStdout)
	launch(errR, realStderr)

	os.Stdout = outW
	os.Stderr = errW
	log.SetOutput(errW)

	restore := func() {
		os.Stdout = realStdout
		os.Stderr = realStderr
		log.SetOutput(realLogOutput)
		_ = outW.Close()
		_ = errW.Close()
		wg.Wait()
		_ = outR.Close()
		_ = errR.Close()
	}

	return restore, nil
}
