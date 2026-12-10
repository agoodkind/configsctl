package providerreleases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"goodkind.io/configsctl/internal/tofuplansource"
)

type providerPlanKey struct{}

var (
	errMissingPlanLock       = errors.New("the provider record must contain a complete lock")
	errDuplicatePlanProvider = errors.New("the provider record repeats the selected provider")
	errInvalidPlanLockBlock  = errors.New("the provider record contains an invalid lock block")
	errPlanLockVersion       = errors.New("the provider lock does not match the selected release")
	errPlanLockRelease       = errors.New("the provider lock is missing a selected release")
	errSavedPlanChanged      = errors.New(
		"the saved plan changed after provider selection. Retry with the intended saved plan",
	)
	errPlanDigestMismatch = errors.New("the provider record belongs to a different saved plan")
)

type providerPlanRecord struct {
	Releases   []providerReleaseSelection `json:"releases"`
	Lock       []byte                     `json:"lock"`
	PlanSHA256 string                     `json:"plan_sha256"`
	path       string
	bootstrap  bool
}

func (record *providerPlanRecord) removeUnusedReleases() error {
	file, err := providerLockDocument(record.Lock)
	if err != nil {
		return err
	}

	selections := providerLockSelections(file)
	record.Releases = slices.DeleteFunc(
		record.Releases,
		func(release providerReleaseSelection) bool {
			_, selected := selections[release.Source]

			return !selected
		},
	)

	return nil
}

func providerPlanDigest(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".providers.json")
}

func providerPlanPath(plan string) (string, error) {
	source, err := tofuplansource.Path(plan)
	if err != nil {
		slog.Error("providers.plan_record_path_failed", "err", err)

		return "", fmt.Errorf("locate the saved plan source record: %w", err)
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
		return providerPlanRecord{}, fmt.Errorf("read the provider record: %w", err)
	}

	var record providerPlanRecord
	if err := json.Unmarshal(data, &record); err != nil {
		slog.Error("providers.plan_record_decode_failed", "err", err)

		return providerPlanRecord{}, fmt.Errorf("decode the provider record: %w", err)
	}

	if record.Lock == nil {
		return providerPlanRecord{}, errMissingPlanLock
	}

	if record.PlanSHA256 != providerPlanDigest(path) {
		return providerPlanRecord{}, errPlanDigestMismatch
	}

	record.path = path

	return record, nil
}

func (record *providerPlanRecord) rows(releases map[string]string) ([]pinRow, error) {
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
			slog.Error(
				"providers.plan_record_duplicate",
				"source",
				row.source,
				"err",
				errDuplicatePlanProvider,
			)

			return fmt.Errorf("%s: %w", row.source, errDuplicatePlanProvider)
		}

		versions[row.source] = row.version
	}

	for _, block := range file.Body().Blocks() {
		labels := block.Labels()
		if block.Type() != providerBlock || len(labels) != 1 {
			return errInvalidPlanLockBlock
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
			return fmt.Errorf("%s: %w", source, errPlanLockVersion)
		}

		delete(versions, source)
	}

	if len(versions) != 0 {
		return errPlanLockRelease
	}

	return nil
}

// RecordPlan saves the provider selection for a completed plan.
//
// It stores the record beside the source record for the same plan bytes.
//
// Example:
//
//	if err := RecordPlan(ctx, "saved.tfplan"); err != nil {
//		return err
//	}
func RecordPlan(ctx context.Context, plan string) error {
	record, ok := ctx.Value(providerPlanKey{}).(providerPlanRecord)
	if !ok {
		return nil
	}

	path, err := providerPlanPath(plan)
	if err != nil {
		return err
	}

	record.PlanSHA256 = providerPlanDigest(path)
	data, err := json.Marshal(record)
	if err != nil {
		slog.Error("providers.plan_record_encode_failed", "err", err)

		return fmt.Errorf("encode saved plan provider selection: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), providerDirectoryMode); err != nil {
		slog.Error("providers.plan_record_cache_failed", "path", path, "err", err)

		return fmt.Errorf("create the saved plan provider cache: %w", err)
	}

	return writeProviderFile(path, data)
}

// RequirePlan checks that apply copied the plan used for provider selection.
//
// Callers pass the private copy immediately before validating and applying it.
//
// Example:
//
//	if err := RequirePlan(ctx, "private/saved.tfplan"); err != nil {
//		return err
//	}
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
		return errSavedPlanChanged
	}

	return nil
}
