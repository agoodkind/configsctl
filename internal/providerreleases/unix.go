//go:build unix

package providerreleases

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

var errWorkspaceProviderLease = errors.New(
	"another configsctl tofu command uses providers here. Wait for it to finish",
)

// processRunning reports whether a process with the pid exists. A process of
// another user answers EPERM, which still means the process exists.
func processRunning(pid int) (bool, error) {
	err := syscall.Kill(pid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true, nil
	}

	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}

	slog.Error("providers.process_check_failed", "pid", pid, "err", err)

	return false, fmt.Errorf("check process %d: %w", pid, err)
}

func leaseProviderWorkspace(workspace string) (func(), error) {
	directory, err := os.Open(workspace)
	if err != nil {
		slog.Error("providers.lease_open_failed", "workspace", workspace, "err", err)

		return nil, fmt.Errorf(
			"open workspace %s for provider lock coordination: %w",
			workspace,
			err,
		)
	}

	if err := unix.Flock(int(directory.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = directory.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: %w", workspace, errWorkspaceProviderLease)
		}

		slog.Error("providers.lease_acquire_failed", "workspace", workspace, "err", err)

		return nil, fmt.Errorf("acquire the provider lock lease for %s: %w", workspace, err)
	}

	return func() { _ = directory.Close() }, nil
}
