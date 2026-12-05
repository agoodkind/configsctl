// This command checks committed Terraform changes for new source findings.

package configscli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"goodkind.io/configsctl/internal/sourcelint"
)

const (
	lintBaseFlag         = "--base"
	lintReleaseOwnerFlag = "--release-owner"
	lintBaseArgs         = 2
	lintOwnerArgs        = 4
)

var (
	errHygieneUsage = errors.New(
		"usage: configsctl lint --base <revision> [--release-owner <owner>]",
	)
	errHygieneFinding = errors.New("new Terraform hygiene violations")
)

func runLintHygiene(args []string) error {
	if len(args) != lintBaseArgs && len(args) != lintOwnerArgs ||
		len(args) == lintOwnerArgs && (args[2] != lintReleaseOwnerFlag || args[3] == "") {
		return errHygieneUsage
	}

	owner := ""
	if len(args) == lintOwnerArgs {
		owner = args[3]
	}

	loaded, err := loadNativeSettings(settingsFile)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	findings, err := sourcelint.Hygiene(ctx, loaded.Tofu.WorkspacesDir, args[1], owner)
	if err != nil {
		slog.Error("Terraform hygiene check failed", "err", err)

		return fmt.Errorf("check Terraform hygiene: %w", err)
	}

	count := 0

	for _, finding := range findings {
		severity := "warning"
		if finding.Blocking {
			severity = "error"
			count++
		}

		fmt.Fprintf(
			os.Stderr,
			"%s: %s: %s (%s)\n",
			finding.Location.String(),
			severity,
			finding.Message,
			finding.Rule,
		)
	}

	if count > 0 {
		return fmt.Errorf("%d %w", count, errHygieneFinding)
	}

	return nil
}
