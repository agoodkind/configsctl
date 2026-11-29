// Command configsctl manages infrastructure and referenced 1Password secrets.
package main

import (
	"log/slog"
	"os"

	"goodkind.io/configsctl/internal/configscli"
)

func main() {
	if err := configscli.Run(os.Args); err != nil {
		slog.Error("configsctl failed", "err", err)
		os.Exit(configscli.ExitCode(err))
	}
}
