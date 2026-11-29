package gate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"goodkind.io/configsctl/internal/redact"
	"goodkind.io/configsctl/internal/vault"
)

var (
	errNoSecrets    = errors.New("the vault has no secret values")
	errGateToken    = errors.New("set OP_SERVICE_ACCOUNT_TOKEN for the gate")
	errSecretLoader = errors.New("configure the gate secret loader")
)

// The vault lookup uses the controller checkout because sshd starts the forced
// command in root's home directory.
func (s Server) secretPatterns() ([]redact.Pattern, error) {
	if s.ServiceAccountToken == "" {
		return nil, errGateToken
	}

	if s.LoadSecretPatterns == nil {
		return nil, errSecretLoader
	}

	patterns, err := s.LoadSecretPatterns(s.Repo.Dir, s.ServiceAccountToken)
	if err != nil {
		slog.Error("gate.secrets.load_failed", "root", s.Repo.Dir, "err", err)
		return nil, fmt.Errorf("load the vault under %s: %w", s.Repo.Dir, err)
	}

	count := 0

	for _, pattern := range patterns {
		if pattern.Label != vault.ServiceAccountEnvironment {
			count++
		}
	}

	if count == 0 {
		return nil, fmt.Errorf("vault under %s: %w", s.Repo.Dir, errNoSecrets)
	}

	if badKey, ok := redact.Validate(patterns); !ok {
		return nil, fmt.Errorf(
			"vault key %q has a value shorter than %d characters",
			badKey,
			redact.MinLen,
		)
	}

	return patterns, nil
}

func (s Server) withheld(req Request, cause error) outcome {
	stored := req
	stored.ExtraVars = nil
	slog.Error(
		"gate.secrets.unavailable",
		"requester",
		s.Requester,
		"kind",
		string(req.Kind),
		"err",
		cause,
	)

	return outcome{
		stored: stored,
		run:    "",
		err:    fmt.Errorf("refuse the request without vault secret patterns: %w", cause),
	}
}

func (s Server) answer(ctx context.Context, req, stored Request, secrets []redact.Pattern) outcome {
	out := redact.New(s.Out, secrets)
	masked := s
	masked.Out = out
	run, err := masked.dispatch(ctx, req, stored)
	if closeErr := out.Close(); closeErr != nil {
		slog.Error("gate.answer.flush_failed", "run", run, "err", closeErr)
		err = errors.Join(err, fmt.Errorf("flush the answer: %w", closeErr))
	}

	return outcome{stored: stored, run: run, err: err}
}
