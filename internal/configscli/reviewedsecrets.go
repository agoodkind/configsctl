package configscli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"goodkind.io/configsctl/internal/redact"
	"goodkind.io/configsctl/internal/statemigration"
	"goodkind.io/configsctl/internal/vault"
)

var errReviewedRestoreCommit = errors.New(
	"restore verification requires the reviewed original configuration commit",
)

func runReviewedMigration(
	ctx context.Context,
	manifest statemigration.Manifest,
	directory string,
	token string,
	parsed migrationArguments,
) error {
	snapshots, patterns, err := migrationSecretSnapshots(ctx, manifest, token, parsed.Action)
	if err != nil {
		return err
	}

	restore, err := installRedaction(patterns)
	if err != nil {
		return err
	}
	defer restore()

	ctx = vault.WithSnapshots(ctx, snapshots)
	err = executeReviewedMigration(ctx, manifest, directory, token, parsed)

	return redactCommandError(err, patterns)
}

func migrationSecretSnapshots(
	ctx context.Context,
	manifest statemigration.Manifest,
	token string,
	action migrationAction,
) (map[string]*vault.Snapshot, []redact.Pattern, error) {
	snapshots := make(map[string]*vault.Snapshot)
	var patterns []redact.Pattern

	reviewedCheckouts := []struct {
		directory string
		commit    string
	}{
		{directory: manifest.ConfigurationDirectory, commit: manifest.Commit},
		{directory: manifest.RestoreConfigurationDirectory, commit: manifest.RestoreCommit},
	}
	if action == migrationVerifyRestored {
		current, err := currentRestoreCheckout(ctx, manifest.RestoreCommit)
		if err != nil {
			return nil, nil, err
		}

		reviewedCheckouts = append(
			reviewedCheckouts,
			struct {
				directory string
				commit    string
			}{
				directory: current,
				commit:    manifest.RestoreCommit,
			},
		)
	}

	for _, reviewed := range reviewedCheckouts {
		configuration, err := reviewedMigrationConfiguration(
			ctx,
			reviewed.directory,
			reviewed.commit,
		)
		if err != nil {
			return nil, nil, err
		}

		path, err := filepath.EvalSymlinks(filepath.Join(configuration, defaultVaultFile))
		if err != nil {
			slog.Error("migration.secrets.path_failed", "configuration", configuration, "err", err)

			return nil, nil, fmt.Errorf("resolve reviewed secret manifest path: %w", err)
		}

		if _, loaded := snapshots[path]; loaded {
			continue
		}

		snapshot, err := vault.LoadSnapshot(ctx, path, token)
		if err != nil {
			slog.Error("migration.secrets.load_failed", "path", path, "err", err)

			return nil, nil, fmt.Errorf("load reviewed migration secrets: %w", err)
		}

		resolved := snapshot.Patterns()
		if key, valid := redact.Validate(resolved); !valid {
			return nil, nil, &shortSecretError{key: key}
		}

		snapshots[path] = snapshot
		patterns = append(patterns, resolved...)
	}

	return snapshots, patterns, nil
}

func currentRestoreCheckout(ctx context.Context, commit string) (string, error) {
	revision, err := migrationRevision(ctx)
	if err != nil {
		return "", err
	}

	if revision != commit {
		return "", errReviewedRestoreCommit
	}

	current, err := filepath.Abs(".")
	if err != nil {
		slog.Error("migration.restore.path_failed", "err", err)

		return "", fmt.Errorf("resolve the current restore checkout: %w", err)
	}

	return reviewedMigrationConfiguration(ctx, current, commit)
}
