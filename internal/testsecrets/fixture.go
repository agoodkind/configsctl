// Package testsecrets supplies synthetic SDK items for integration tests.
package testsecrets

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	onepassword "github.com/1password/onepassword-sdk-go"
)

// Token authenticates the synthetic SDK adapter.
const Token = "synthetic-service-account-token-0001"

// EnvironmentVariable selects the synthetic item file.
const (
	EnvironmentVariable = "CONFIGSCTL_TEST_SECRET_STORE"
	vaultID             = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
)

const referenceParts = 3

var (
	errFixtureSource    = errors.New("locate SDK fixture source")
	errFixtureReference = errors.New("invalid fixture reference")
	errFixtureField     = errors.New("fixture field is missing")
	errFixtureItem      = errors.New("fixture item is missing")
)

type scope struct {
	Host        string `json:"host"`
	Environment string `json:"environment"`
	Concern     string `json:"concern"`
}

type entry struct {
	Reference string `json:"reference"`
	Scope     scope  `json:"scope"`
}

type manifest struct {
	Version int              `json:"version"`
	Secrets map[string]entry `json:"secrets"`
}

// Path selects an item store outside the committed configuration tree.
//
// Tests pass their temporary home directory to keep item values separate from
// the manifest.
//
// Example:
//
//	fmt.Println(Path("/tmp/home")) // /tmp/home/secret-items.json
func Path(home string) string { return filepath.Join(home, "secret-items.json") }

// Environment configures a subprocess to use synthetic SDK items.
//
// Assignments select the fixture token and the separate item file.
//
// Example:
//
//	command.Env = append(command.Env, Environment(home)...)
func Environment(home string) []string {
	return []string{"OP_SERVICE_ACCOUNT_TOKEN=" + Token, EnvironmentVariable + "=" + Path(home)}
}

// Register adds immutable references and SDK items before exercising the CLI.
//
// Existing keys retain their references when tests replace a value.
//
// Example:
//
//	Register(t, root, home, map[string]string{"password": "synthetic-value"})
//	// Effect: writes root/secrets.json and home/secret-items.json.
func Register(t *testing.T, root, home string, values map[string]string) {
	t.Helper()
	filename := filepath.Join(root, "secrets.json")
	definition := manifest{Version: 1, Secrets: map[string]entry{}}
	if data, err := os.ReadFile(filename); err == nil {
		if err := json.Unmarshal(data, &definition); err != nil {
			t.Fatal(err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	items := map[string]onepassword.Item{}
	if data, err := os.ReadFile(Path(home)); err == nil {
		if err := json.Unmarshal(data, &items); err != nil {
			t.Fatal(err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	for key, value := range values {
		digest := sha256.Sum256([]byte(key))
		itemID := strings.ToLower(base32.StdEncoding.EncodeToString(digest[:]))[:26]
		definition.Secrets[key] = entry{
			Reference: "op://" + vaultID + "/" + itemID + "/credential",
			Scope:     scope{Host: "fixture", Environment: "test", Concern: "integration"},
		}
		items[vaultID+"/"+itemID] = onepassword.Item{
			ID:       itemID,
			VaultID:  vaultID,
			Title:    key,
			Category: onepassword.ItemCategoryAPICredentials,
			Fields: []onepassword.ItemField{
				{
					ID:        "credential",
					Title:     "credential",
					FieldType: onepassword.ItemFieldTypeConcealed,
					Value:     value,
				},
			},
		}
	}

	manifestData, err := json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}

	itemData, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}

	writeJSON(t, filename, manifestData)
	writeJSON(t, Path(home), itemData)
}

func writeJSON(t *testing.T, filename string, data []byte) {
	t.Helper()
	slog.Debug("Write synthetic SDK fixture", "path", filename)
	if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filename, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Overlay replaces only the SDK transport boundary in the subprocess binary.
//
// Tests build the real CLI with a synthetic item backend.
//
// Example:
//
//	overlayPath, err := Overlay(t.TempDir())
//	if err != nil {
//		t.Fatal(err)
//	}
//	fmt.Println(overlayPath)
func Overlay(directory string) (string, error) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		return "", errFixtureSource
	}

	root := filepath.Dir(filepath.Dir(filepath.Dir(source)))
	replacements := struct {
		Replace map[string]string `json:"Replace"`
	}{
		Replace: map[string]string{
			filepath.Join(root, "internal", "vault", "sdk.go"): filepath.Join(
				root,
				"internal",
				"testsecrets",
				"testdata",
				"sdk.go",
			),
		},
	}
	data, err := json.Marshal(replacements)
	if err != nil {
		slog.Error("Resolve synthetic SDK fixture", "err", err)

		return "", fmt.Errorf("SDK fixture: %w", err)
	}

	filename := filepath.Join(directory, "sdk-overlay.json")
	if err := os.WriteFile(filename, data, 0o600); err != nil {
		slog.Error("Resolve synthetic SDK fixture", "err", err)

		return "", fmt.Errorf("SDK fixture: %w", err)
	}

	return filename, nil
}

// Backend implements SDK operations against synthetic item JSON.
type Backend struct{ Path string }

// Resolve reads one field from a synthetic SDK item.
//
// References select immutable vault, item, and field identifiers.
//
// Example:
//
//	value, err := backend.Resolve(ctx, reference)
//	if err != nil {
//		return err
//	}
//	fmt.Println(value)
func (backend Backend) Resolve(ctx context.Context, reference string) (string, error) {
	parts := strings.Split(strings.TrimPrefix(reference, "op://"), "/")
	if len(parts) != referenceParts {
		return "", errFixtureReference
	}

	item, err := backend.Get(ctx, parts[0], parts[1])
	if err != nil {
		slog.Error("Resolve synthetic SDK fixture", "err", err)

		return "", fmt.Errorf("SDK fixture: %w", err)
	}

	for _, field := range item.Fields {
		if field.ID == parts[2] {
			return field.Value, nil
		}
	}

	return "", errFixtureField
}

// ResolveAll resolves the requested synthetic fields in one SDK call.
//
// Responses include the item and vault identifiers checked by the store.
//
// Example:
//
//	response, err := backend.ResolveAll(ctx, references)
//	if err != nil {
//		return err
//	}
//	fmt.Println(len(response.IndividualResponses))
func (backend Backend) ResolveAll(
	ctx context.Context,
	references []string,
) (onepassword.ResolveAllResponse, error) {
	responses := make(
		map[string]onepassword.Response[onepassword.ResolvedReference, onepassword.ResolveReferenceError],
		len(references),
	)
	for _, reference := range references {
		value, err := backend.Resolve(ctx, reference)
		if err != nil {
			slog.Error("Resolve synthetic SDK fields", "err", err)

			return onepassword.ResolveAllResponse{}, fmt.Errorf("resolve synthetic fields: %w", err)
		}

		parts := strings.Split(strings.TrimPrefix(reference, "op://"), "/")
		responses[reference] = onepassword.Response[onepassword.ResolvedReference, onepassword.ResolveReferenceError]{
			Content: &onepassword.ResolvedReference{
				Secret:  value,
				VaultID: parts[0],
				ItemID:  parts[1],
			},
		}
	}

	return onepassword.ResolveAllResponse{IndividualResponses: responses}, nil
}

// Get reads a synthetic SDK item by immutable identifiers.
//
// Missing items return an error before a mutation can proceed.
//
// Example:
//
//	item, err := backend.Get(ctx, vaultID, itemID)
//	if err != nil {
//		return err
//	}
//	fmt.Println(item.Title)
func (backend Backend) Get(_ context.Context, vault, item string) (onepassword.Item, error) {
	items, err := backend.read()
	if err != nil {
		slog.Error("Update or read synthetic SDK item", "err", err)

		return onepassword.Item{}, fmt.Errorf("SDK fixture: %w", err)
	}

	value, exists := items[vault+"/"+item]
	if !exists {
		return onepassword.Item{}, errFixtureItem
	}

	return value, nil
}

// Put updates an existing synthetic SDK item.
//
// Updates preserve other items in the fixture file.
//
// Example:
//
//	updated, err := backend.Put(ctx, item)
//	if err != nil {
//		return err
//	}
//	fmt.Println(updated.ID)
func (backend Backend) Put(_ context.Context, item onepassword.Item) (onepassword.Item, error) {
	items, err := backend.read()
	if err != nil {
		slog.Error("Update or read synthetic SDK item", "err", err)

		return onepassword.Item{}, fmt.Errorf("SDK fixture: %w", err)
	}

	key := item.VaultID + "/" + item.ID
	if _, exists := items[key]; !exists {
		return onepassword.Item{}, errFixtureItem
	}

	items[key] = item
	data, err := json.Marshal(items)
	if err != nil {
		slog.Error("Update or read synthetic SDK item", "err", err)

		return onepassword.Item{}, fmt.Errorf("SDK fixture: %w", err)
	}

	if err := os.WriteFile(backend.Path, data, 0o600); err != nil {
		slog.Error("Update or read synthetic SDK item", "err", err)

		return onepassword.Item{}, fmt.Errorf("SDK fixture: %w", err)
	}

	slog.Debug("Update synthetic SDK item", "vault_id", item.VaultID, "item_id", item.ID)

	return item, nil
}

func (backend Backend) read() (map[string]onepassword.Item, error) {
	data, err := os.ReadFile(backend.Path)
	if err != nil {
		slog.Error("Read synthetic SDK items", "err", err)

		return nil, fmt.Errorf("SDK fixture: %w", err)
	}

	var items map[string]onepassword.Item
	if err := json.Unmarshal(data, &items); err != nil {
		slog.Error("Read synthetic SDK items", "err", err)

		return nil, fmt.Errorf("SDK fixture: %w", err)
	}

	return items, nil
}
