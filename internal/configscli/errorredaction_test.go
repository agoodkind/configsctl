package configscli

import (
	"fmt"
	"testing"

	"goodkind.io/configsctl/internal/redact"
)

func TestRedactedErrorPreservesChildStatus(t *testing.T) {
	const marker = "synthetic-secret-in-error"
	err := fmt.Errorf("%s: %w", marker, &exitCodeError{code: 2})
	masked := redactCommandError(err, []redact.Pattern{{Value: []byte(marker), Label: "field"}})
	if ExitCode(masked) != 2 || masked.Error() != "<redacted:field>: tofu exited with status 2" {
		t.Fatalf("redacted error lost its message or child status: %v", masked)
	}
}
