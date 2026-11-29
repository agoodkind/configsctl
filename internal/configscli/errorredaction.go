package configscli

import (
	"os"
	"strings"

	"goodkind.io/configsctl/internal/redact"
	"goodkind.io/configsctl/internal/vault"
)

type redactedCommandError struct {
	message string
	cause   error
}

func (e *redactedCommandError) Error() string { return e.message }

func (e *redactedCommandError) Unwrap() error { return e.cause }

func tokenPatterns() []redact.Pattern {
	return []redact.Pattern{
		{
			Value: []byte(os.Getenv(vault.ServiceAccountEnvironment)),
			Label: vault.ServiceAccountEnvironment,
		},
	}
}

// redactCommandError masks returned errors after stream redaction ends.
func redactCommandError(err error, patterns []redact.Pattern) error {
	if err == nil {
		return nil
	}

	var message strings.Builder
	writer := redact.New(&message, patterns)
	_, _ = writer.Write([]byte(err.Error()))
	_ = writer.Close()

	return &redactedCommandError{message: message.String(), cause: err}
}
