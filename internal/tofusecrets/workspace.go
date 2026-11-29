package tofusecrets

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"goodkind.io/configsctl/internal/vault"
)

const tofuVariablePrefix = "TF_VAR_"

// ReadAssignments returns the secrets that OpenTofu can read.
//
// Environment mode passes the configured variables. The 1Password mode exports
// manifest keys that match declared variables or start with the configured
// prefix.
//
// For a manifest key named API_TOKEN and prefix API_, the result includes
// TOKEN=<resolved value>. A declared API_TOKEN variable instead produces
// TF_VAR_API_TOKEN=<resolved value>.
//
//	Manifest key: API_TOKEN
//	Prefix: API_
//	Declared variables: API_TOKEN
//	Assignment: TF_VAR_API_TOKEN=<resolved value>
func (input *Environment) ReadAssignments(
	ctx context.Context,
	names []string,
	prefix string,
	file string,
	serviceToken string,
) ([]string, error) {
	if input != nil {
		return input.assignments(), nil
	}

	values, err := vault.ValuesContext(ctx, file, serviceToken)
	if err != nil {
		slog.Error("Read the vault for OpenTofu variables", "err", err)

		return nil, fmt.Errorf("read vault for tofu variables: %w", err)
	}

	assignments := []string{vault.ServiceAccountEnvironment + "=" + serviceToken}

	exportedAsVariable := make(map[string]bool, len(names))
	for _, name := range names {
		value, ok := values[name]
		if !ok {
			continue
		}

		assignments = append(assignments, tofuVariablePrefix+name+"="+value)
		exportedAsVariable[name] = true
	}

	var envKeys []string

	for key := range values {
		// A declared input already exported this vault key.
		if exportedAsVariable[key] {
			continue
		}

		if name, ok := strings.CutPrefix(key, prefix); ok && name != "" {
			envKeys = append(envKeys, key)
		}
	}

	sort.Strings(envKeys)

	for _, key := range envKeys {
		assignments = append(assignments, strings.TrimPrefix(key, prefix)+"="+values[key])
	}

	return assignments, nil
}
