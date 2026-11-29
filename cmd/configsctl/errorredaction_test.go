package main_test

import (
	"os"
	"strings"
	"testing"

	"goodkind.io/configsctl/internal/testsecrets"
)

func TestCommandErrorsRedactSecretsAfterDispatch(t *testing.T) {
	const token = testsecrets.Token
	tree := newConfigsTree(t)

	for _, test := range []struct {
		name  string
		args  []string
		value string
	}{
		{name: "token", args: []string{token}, value: token},
		{name: "resolved field", args: []string{"secret", vaultAlphaValue}, value: vaultAlphaValue},
	} {
		t.Run(
			test.name,
			func(t *testing.T) {
				result := runConfigsctlWithEnv(
					t,
					tree,
					os.Getenv("PATH"),
					[]string{"OP_SERVICE_ACCOUNT_TOKEN=" + token},
					test.args...,
				)
				output := result.stdout + result.stderr
				if result.exitCode != 1 || strings.Contains(output, test.value) ||
					!strings.Contains(output, "<redacted:") {
					t.Fatalf(
						"command error did not redact its secret: exit=%d output=%s",
						result.exitCode,
						output,
					)
				}
			},
		)
	}
}
