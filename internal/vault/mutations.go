package vault

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	onepassword "github.com/1password/onepassword-sdk-go"
	"go.yaml.in/yaml/v4"
)

// SetSecrets updates referenced fields from a YAML key-to-value mapping.
//
// Every key must already reference a remote field.
//
// Example:
//
//	_, keys, err := SetSecrets("api_token: replacement\n", File, token)
//	if err != nil {
//		return err
//	}
//	fmt.Println(keys) // [api_token]
func SetSecrets(input, path, token string) ([]string, []string, error) {
	store, err := Open(context.Background(), path, token)
	if err != nil {
		return nil, nil, err
	}

	var values map[string]string
	if err := yaml.Unmarshal([]byte(input), &values); err != nil {
		return nil, nil, errMappingRequired
	}

	if len(values) == 0 {
		return nil, nil, errMappingRequired
	}

	keys, err := store.Set(context.Background(), values)

	return nil, keys, err
}

// Set updates existing 1Password fields.
//
// Every supplied key must already have a manifest reference.
//
// Example:
//
//	keys, err := store.Set(ctx, values)
//	if err != nil {
//		return err
//	}
//	fmt.Println(keys)
func (s *Store) Set(ctx context.Context, values map[string]string) ([]string, error) {
	keys := sortedKeys(values)
	items, err := s.prepareItems(ctx, keys)
	if err != nil {
		return nil, err
	}

	for index := range items {
		for _, key := range items[index].keys {
			fieldID := referenceParts(s.manifest.Secrets[key].Reference)[2]

			for field := range items[index].item.Fields {
				if items[index].item.Fields[field].ID == fieldID {
					items[index].item.Fields[field].Value = values[key]
				}
			}
		}
	}

	return s.writeItems(ctx, items)
}

// RenameSecret changes a logical key and preserves its remote field reference.
//
// The old key must exist, and the new key must be absent.
//
// Example:
//
//	if err := RenameSecret("old_key", "new_key", File, token); err != nil {
//		return err
//	}
func RenameSecret(oldKey, newKey, path, token string) error {
	manifest, err := ReadManifest(path)
	if err != nil {
		return err
	}

	entry, ok := manifest.Secrets[oldKey]
	if !ok {
		return secretError(oldKey, errMissingKey)
	}

	if _, ok := manifest.Secrets[newKey]; ok {
		return secretError(newKey, errExistingKey)
	}

	delete(manifest.Secrets, oldKey)
	manifest.Secrets[newKey] = entry

	return writeManifest(path, manifest)
}

// DeleteSecrets removes remote fields and their manifest entries.
//
// Completed deletions update the manifest even if a later remote write fails.
//
// Example:
//
//	if err := DeleteSecrets([]string{"api_token"}, File, token); err != nil {
//		return err
//	}
func DeleteSecrets(keys []string, path, token string) error {
	store, err := Open(context.Background(), path, token)
	if err != nil {
		return err
	}

	return store.Delete(context.Background(), keys)
}

// Delete removes remote fields before removing their manifest entries.
//
// A remote failure removes completed keys and preserves remaining references.
//
// Example:
//
//	if err := store.Delete(ctx, []string{"api_token"}); err != nil {
//		return err
//	}
func (s *Store) Delete(ctx context.Context, keys []string) error {
	items, err := s.prepareItems(ctx, keys)
	if err != nil {
		return err
	}

	for index := range items {
		remove := make(map[string]bool, len(items[index].keys))
		for _, key := range items[index].keys {
			remove[referenceParts(s.manifest.Secrets[key].Reference)[2]] = true
		}

		fields := make([]onepassword.ItemField, 0, len(items[index].item.Fields))
		for _, field := range items[index].item.Fields {
			if !remove[field.ID] {
				fields = append(fields, field)
			}
		}

		items[index].item.Fields = fields
	}

	completed, remoteErr := s.writeItems(ctx, items)
	if len(completed) == 0 {
		return remoteErr
	}

	for _, key := range completed {
		delete(s.manifest.Secrets, key)
	}

	if err := writeManifest(s.path, s.manifest); err != nil {
		slog.Error("secrets.delete.manifest_failed", "completed_keys", completed, "err", err)

		return fmt.Errorf(
			"deleted remote fields for %s; update the manifest to remove these keys: %w",
			strings.Join(completed, ", "),
			err,
		)
	}

	return remoteErr
}

type itemUpdate struct {
	item onepassword.Item
	keys []string
}

func referenceParts(reference string) []string {
	return strings.Split(strings.TrimPrefix(reference, "op://"), "/")
}

func (s *Store) prepareItems(ctx context.Context, keys []string) ([]itemUpdate, error) {
	groups := make(map[string][]string)
	seen := make(map[string]bool)

	for _, key := range keys {
		entry, ok := s.manifest.Secrets[key]
		if !ok {
			return nil, secretError(key, errMissingKey)
		}

		if seen[key] {
			return nil, secretError(key, errDuplicateKey)
		}

		seen[key] = true
		parts := referenceParts(entry.Reference)
		group := parts[0] + "/" + parts[1]
		groups[group] = append(groups[group], key)
	}

	items := make([]itemUpdate, 0, len(groups))
	for _, group := range sortedKeys(groups) {
		parts := strings.Split(group, "/")
		item, err := s.backend.Get(ctx, parts[0], parts[1])
		if err != nil {
			return nil, secretError(strings.Join(groups[group], ", "), errReadItem)
		}

		for _, key := range groups[group] {
			fieldID := referenceParts(s.manifest.Secrets[key].Reference)[2]
			found := false

			for _, field := range item.Fields {
				if field.ID == fieldID {
					found = true
				}
			}

			if !found {
				return nil, secretError(key, errMissingField)
			}
		}

		items = append(items, itemUpdate{item: item, keys: groups[group]})
	}

	return items, nil
}

func (s *Store) writeItems(ctx context.Context, items []itemUpdate) ([]string, error) {
	completed := make([]string, 0)

	for _, update := range items {
		if _, err := s.backend.Put(ctx, update.item); err != nil {
			slog.Error(
				"secrets.item.update_failed",
				"keys",
				update.keys,
				"completed_keys",
				completed,
				"err",
				fmt.Sprintf("%T", err),
			)

			return completed, fmt.Errorf(
				"%w for keys %s; completed keys: %v",
				errWriteItem,
				strings.Join(update.keys, ", "),
				completed,
			)
		}

		completed = append(completed, update.keys...)
	}

	return completed, nil
}
