package vault

import (
	"context"
	"errors"
	"os"

	"goodkind.io/configsctl/internal/testsecrets"
)

func newBackend(_ context.Context, token string) (Backend, error) {
	if token != testsecrets.Token {
		return nil, errors.New("invalid synthetic service account token")
	}
	path := os.Getenv(testsecrets.EnvironmentVariable)
	if path == "" {
		return nil, errors.New("set the synthetic SDK item store path")
	}
	return testsecrets.Backend{Path: path}, nil
}
