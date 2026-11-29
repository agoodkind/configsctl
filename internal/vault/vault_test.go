package vault_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	onepassword "github.com/1password/onepassword-sdk-go"
	"goodkind.io/configsctl/internal/vault"
)

const (
	fixtureVault = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	firstItem    = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	secondItem   = "cccccccccccccccccccccccccc"
)

type memoryBackend struct {
	items           map[string]onepassword.Item
	writes          []string
	failItem        string
	resolveError    error
	batchCalls      int
	omitReference   string
	invalidIdentity bool
}

func (b *memoryBackend) ResolveAll(
	ctx context.Context,
	references []string,
) (onepassword.ResolveAllResponse, error) {
	b.batchCalls++
	response := onepassword.ResolveAllResponse{
		IndividualResponses: make(
			map[string]onepassword.Response[onepassword.ResolvedReference, onepassword.ResolveReferenceError],
		),
	}

	for _, reference := range references {
		if reference == b.omitReference {
			continue
		}

		value, err := b.Resolve(ctx, reference)
		if err != nil {
			return onepassword.ResolveAllResponse{}, err
		}

		parts := strings.Split(strings.TrimPrefix(reference, "op://"), "/")
		content := &onepassword.ResolvedReference{
			Secret:  value,
			VaultID: parts[0],
			ItemID:  parts[1],
		}
		if b.invalidIdentity {
			content.VaultID = "wrong"
		}

		response.IndividualResponses[reference] = onepassword.Response[onepassword.ResolvedReference, onepassword.ResolveReferenceError]{
			Content: content,
		}
	}

	return response, nil
}

func TestBulkResolutionRejectsIncompleteOrMismatchedResults(t *testing.T) {
	for _, invalidIdentity := range []bool{false, true} {
		store, backend, _, manifest := newFixture(t)
		if invalidIdentity {
			backend.invalidIdentity = true
		} else {
			backend.omitReference = manifest.Secrets["beta"].Reference
		}

		values, err := store.Values(context.Background())
		if err == nil || values != nil {
			t.Fatal("invalid SDK batch returned usable values")
		}
	}
}

func (b *memoryBackend) Resolve(_ context.Context, reference string) (string, error) {
	if b.resolveError != nil {
		return "", b.resolveError
	}

	parts := strings.Split(strings.TrimPrefix(reference, "op://"), "/")
	for _, field := range b.items[parts[1]].Fields {
		if field.ID == parts[2] {
			return field.Value, nil
		}
	}

	return "", errors.New("missing field")
}

func (b *memoryBackend) Get(_ context.Context, _, itemID string) (onepassword.Item, error) {
	item, exists := b.items[itemID]
	if !exists {
		return onepassword.Item{}, errors.New("missing item")
	}

	item.Fields = slices.Clone(item.Fields)

	return item, nil
}

func (b *memoryBackend) Put(_ context.Context, item onepassword.Item) (onepassword.Item, error) {
	if item.ID == b.failItem {
		return onepassword.Item{}, errors.New("SDK response with sensitive diagnostic")
	}

	b.writes = append(b.writes, item.ID)
	b.items[item.ID] = item

	return item, nil
}

func newFixture(t *testing.T) (*vault.Store, *memoryBackend, string, vault.Manifest) {
	t.Helper()
	manifest := vault.Manifest{
		Version: 1,
		Secrets: map[string]vault.Entry{
			"alpha": {
				Reference: "op://" + fixtureVault + "/" + firstItem + "/alpha",
				Scope:     vault.Scope{Host: "shared", Environment: "prod", Concern: "provider"},
			},
			"beta": {
				Reference: "op://" + fixtureVault + "/" + secondItem + "/beta",
				Scope:     vault.Scope{Host: "host", Environment: "qa", Concern: "service"},
			},
		},
	}
	backend := &memoryBackend{
		items: map[string]onepassword.Item{
			firstItem: {
				ID:      firstItem,
				VaultID: fixtureVault,
				Fields: []onepassword.ItemField{
					{ID: "alpha", Value: "alpha original value"},
					{ID: "unrelated", Value: "preserve this value"},
				},
			},
			secondItem: {
				ID:      secondItem,
				VaultID: fixtureVault,
				Fields:  []onepassword.ItemField{{ID: "beta", Value: "beta original value"}},
			},
		},
	}
	path := filepath.Join(t.TempDir(), vault.File)
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := vault.NewStore(path, manifest, backend)
	if err != nil {
		t.Fatal(err)
	}

	return store, backend, path, manifest
}

func TestReadAndUpdateReferencedFields(t *testing.T) {
	store, backend, _, _ := newFixture(t)
	values, err := store.Values(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(
		values,
		map[string]string{"alpha": "alpha original value", "beta": "beta original value"},
	) {
		t.Fatal("resolved values differ")
	}

	if _, err := store.Set(
		context.Background(),
		map[string]string{"alpha": "replacement value", "missing": "must not write"},
	); err == nil {
		t.Fatal("unknown key accepted")
	}

	if len(backend.writes) != 0 {
		t.Fatal("validation failure changed remote fields")
	}

	keys, err := store.Set(context.Background(), map[string]string{"alpha": "replacement value"})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(keys, []string{"alpha"}) {
		t.Fatalf("updated keys = %v", keys)
	}

	if backend.items[firstItem].Fields[0].Value != "replacement value" ||
		backend.items[firstItem].Fields[1].Value != "preserve this value" {
		t.Fatal("field update did not preserve unrelated data")
	}
}

func TestDeleteValidatesBeforeWritingAndRemovesRemoteFields(t *testing.T) {
	store, backend, path, _ := newFixture(t)
	if err := store.Delete(context.Background(), []string{"alpha", "missing"}); err == nil {
		t.Fatal("unknown key accepted")
	}

	if len(backend.writes) != 0 {
		t.Fatal("validation failure changed remote fields")
	}

	if err := store.Delete(context.Background(), []string{"alpha"}); err != nil {
		t.Fatal(err)
	}

	fields := backend.items[firstItem].Fields
	if len(fields) != 1 || fields[0].ID != "unrelated" {
		t.Fatal("remote deletion changed unrelated fields")
	}

	manifest, err := vault.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, exists := manifest.Secrets["alpha"]; exists {
		t.Fatal("deleted reference remains")
	}

	if _, exists := manifest.Secrets["beta"]; !exists {
		t.Fatal("unrelated reference removed")
	}
}

func TestPartialDeletionAllowsReadAndRetry(t *testing.T) {
	store, backend, path, _ := newFixture(t)
	backend.failItem = secondItem
	err := store.Delete(context.Background(), []string{"alpha", "beta"})
	if err == nil || !strings.Contains(err.Error(), "completed keys: [alpha]") {
		t.Fatalf("partial deletion error = %v", err)
	}

	if strings.Contains(err.Error(), "sensitive diagnostic") {
		t.Fatal("SDK error escaped")
	}

	after, err := vault.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, exists := after.Secrets["alpha"]; exists {
		t.Fatal("completed deletion remains referenced")
	}

	if _, exists := after.Secrets["beta"]; !exists {
		t.Fatal("failed deletion lost its reference")
	}

	resumed, err := vault.NewStore(path, after, backend)
	if err != nil {
		t.Fatal(err)
	}

	values, err := resumed.Values(context.Background())
	if err != nil || values["beta"] != "beta original value" {
		t.Fatal("normal reads fail after partial deletion")
	}

	backend.failItem = ""
	if err := resumed.Delete(context.Background(), []string{"beta"}); err != nil {
		t.Fatal(err)
	}

	final, err := vault.ReadManifest(path)
	if err != nil || len(final.Secrets) != 0 {
		t.Fatal("retry did not complete deletion")
	}
}

func TestRenamePreservesReferenceAndScope(t *testing.T) {
	_, _, path, before := newFixture(t)
	if err := vault.RenameSecret("alpha", "renamed", path, "unused"); err != nil {
		t.Fatal(err)
	}

	after, err := vault.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}

	if after.Secrets["renamed"] != before.Secrets["alpha"] {
		t.Fatal("rename changed the reference or scope")
	}

	if _, exists := after.Secrets["alpha"]; exists {
		t.Fatal("old key remains")
	}
}

func TestManifestRejectsAliasesAndMalformedReferences(t *testing.T) {
	_, _, _, manifest := newFixture(t)
	manifest.Secrets["alias"] = manifest.Secrets["alpha"]
	if err := manifest.Validate(); err == nil {
		t.Fatal("reference alias accepted")
	}

	delete(manifest.Secrets, "alias")
	entry := manifest.Secrets["alpha"]
	entry.Reference = "op://vault title/item title/password"
	manifest.Secrets["alpha"] = entry
	if err := manifest.Validate(); err == nil {
		t.Fatal("mutable title reference accepted")
	}
}

func TestSDKFailureDoesNotExposeDiagnostic(t *testing.T) {
	store, backend, _, _ := newFixture(t)
	backend.resolveError = errors.New("sensitive SDK diagnostic")
	_, err := store.Secret(context.Background(), "alpha")
	if err == nil || strings.Contains(err.Error(), "sensitive SDK diagnostic") {
		t.Fatalf("unsafe resolution error: %v", err)
	}
}

func TestTokenRequiresEnvironment(t *testing.T) {
	t.Setenv(vault.ServiceAccountEnvironment, "")
	if _, err := vault.Token(); err == nil {
		t.Fatal("missing token accepted")
	}

	t.Setenv(vault.ServiceAccountEnvironment, "fixture service account token")
	token, err := vault.Token()
	if err != nil || token != "fixture service account token" {
		t.Fatal("token environment was not read")
	}
}

func TestCommandSnapshotReusesBatchAndChecksManifest(t *testing.T) {
	store, backend, path, _ := newFixture(t)
	const token = "fixture service account token"
	snapshot, err := store.Snapshot(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}

	ctx := vault.WithSnapshot(context.Background(), snapshot)
	first, err := vault.ValuesContext(ctx, path, token)
	if err != nil {
		t.Fatal(err)
	}

	first["alpha"] = "caller mutation"
	second, err := vault.ValuesContext(ctx, path, token)
	if err != nil || second["alpha"] != "alpha original value" {
		t.Fatal("snapshot allowed caller mutation")
	}

	if backend.batchCalls != 1 {
		t.Fatalf("resolved batches = %d, want 1", backend.batchCalls)
	}

	if err := os.WriteFile(path, []byte("invalid manifest"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := vault.ValuesContext(ctx, path, token); err == nil {
		t.Fatal("snapshot ignored changed manifest")
	}
}
