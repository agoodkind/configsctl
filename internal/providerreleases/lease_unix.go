//go:build unix

package providerreleases

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func leaseProviderWorkspace(workspace string) (func(), error) {
	directory, err := os.Open(workspace)
	if err != nil {
		return nil, fmt.Errorf(
			"open workspace %s for provider lock coordination: %w",
			workspace,
			err,
		)
	}

	if err := unix.Flock(int(directory.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = directory.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf(
				"another configsctl tofu command uses providers in %s; wait for it to finish",
				workspace,
			)
		}

		return nil, fmt.Errorf("acquire the provider lock lease for %s: %w", workspace, err)
	}

	return func() { _ = directory.Close() }, nil
}
