package providerreleases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"goodkind.io/configsctl/internal/tofuplansource"
)

type providerPlanKey struct{}

type providerPlanRecord struct {
	Releases []providerReleaseSelection `json:"releases"`
	Lock     []byte                     `json:"lock"`
	path     string
}

func providerPlanPath(plan string) (string, error) {
	source, err := tofuplansource.Path(plan)
	if err != nil {
		return "", err
	}

	return strings.TrimSuffix(source, ".json") + ".providers.json", nil
}

func loadProviderPlan(plan string) (providerPlanRecord, error) {
	path, err := providerPlanPath(plan)
	if err != nil {
		return providerPlanRecord{}, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return providerPlanRecord{}, err
	}

	var record providerPlanRecord
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil {
		return providerPlanRecord{}, err
	}

	if decoder.More() || record.Lock == nil {
		return providerPlanRecord{}, errors.New(
			"the provider record must contain one complete lock",
		)
	}

	record.path = path

	return record, nil
}

func (record providerPlanRecord) rows(releases map[string]string) ([]pinRow, error) {
	file, err := providerLockDocument(record.Lock)
	if err != nil {
		return nil, err
	}

	if len(record.Releases) == 0 {
		return nil, requireLockedProviderRows(file, releases, nil)
	}

	platform, err := hostProviderPlatform()
	if err != nil {
		return nil, err
	}

	rows := make([]pinRow, 0, len(record.Releases))
	for _, release := range record.Releases {
		row, err := release.row(releases, platform)
		if err != nil {
			return nil, err
		}

		rows = append(rows, row)
	}

	return rows, requireLockedProviderRows(file, releases, rows)
}

func requireLockedProviderRows(
	file *hclwrite.File,
	releases map[string]string,
	rows []pinRow,
) error {
	versions := make(map[string]string, len(rows))
	for _, row := range rows {
		if versions[row.source] != "" {
			return fmt.Errorf("the selected provider rows repeat %s", row.source)
		}

		versions[row.source] = row.version
	}

	for _, block := range file.Body().Blocks() {
		labels := block.Labels()
		if block.Type() != "provider" || len(labels) != 1 {
			return errors.New("the provider record contains an invalid lock block")
		}

		source := canonicalProviderSource(labels[0])
		if _, dynamic := releases[source]; !dynamic {
			continue
		}

		version := versions[source]
		attribute := block.Body().GetAttribute("version")
		if version == "" || attribute == nil ||
			strings.TrimSpace(string(attribute.Expr().BuildTokens(nil).Bytes())) != string(
				hclwrite.TokensForValue(cty.StringVal(version)).Bytes(),
			) {
			return fmt.Errorf(
				"the provider lock does not match the selected release for %s",
				source,
			)
		}

		delete(versions, source)
	}

	if len(versions) != 0 {
		return errors.New("the provider lock is missing a selected release")
	}

	return nil
}

func RecordPlan(ctx context.Context, plan string) error {
	record, ok := ctx.Value(providerPlanKey{}).(providerPlanRecord)
	if !ok {
		return nil
	}

	path, err := providerPlanPath(plan)
	if err != nil {
		return err
	}

	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode saved plan provider selection: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), providerDirectoryMode); err != nil {
		return fmt.Errorf("create the saved plan provider cache: %w", err)
	}

	return writeProviderFile(path, data)
}

func RequirePlan(ctx context.Context, plan string) error {
	record, ok := ctx.Value(providerPlanKey{}).(providerPlanRecord)
	if !ok || record.path == "" {
		return nil
	}

	path, err := providerPlanPath(plan)
	if err != nil {
		return err
	}

	if path != record.path {
		return errors.New(
			"the saved plan changed after provider selection; retry with the intended saved plan",
		)
	}

	return nil
}
