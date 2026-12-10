package providerreleases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"

	"goodkind.io/configsctl/internal/procgroup"
)

var (
	errProviderAddress = errors.New(
		"provider source must use a lowercase hostname/namespace/type address",
	)
	errProviderRepository = errors.New(
		"provider repository must use the GitHub owner/name form",
	)
	errReleaseSelection    = errors.New("invalid release selection")
	errReleaseAssetName    = errors.New("invalid release archive name")
	errReleaseNotPublished = errors.New(
		"repository has not published a release for the provider",
	)
	errReleaseAssetDigest = errors.New(
		"release archive requires a valid GitHub SHA-256 digest",
	)
	errReleaseAssetUnavailable = errors.New("release has no archive for the current platform")
)

type githubProviderRelease struct {
	ID          int64     `json:"id"`
	Tag         string    `json:"tag_name"`
	Draft       bool      `json:"draft"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []struct {
		Name   string `json:"name"`
		Digest string `json:"digest"`
	} `json:"assets"`
}

type providerReleaseSelection struct {
	Source      string    `json:"source"`
	Repository  string    `json:"repository"`
	Tag         string    `json:"tag"`
	Asset       string    `json:"asset"`
	Digest      string    `json:"digest"`
	Platform    string    `json:"platform"`
	PublishedAt time.Time `json:"published_at"`
	ReleaseID   int64     `json:"release_id"`
}

// Validate checks the entries in tofu.provider_releases.
//
// Each entry uses a fully qualified provider source and a GitHub owner/name.
//
// Example:
//
//	releases := map[string]string{
//		"tofu.example.org/team/local": "team/provider-local",
//	}
//	if err := Validate(releases); err != nil {
//		return err
//	}
func Validate(releases map[string]string) error {
	for _, source := range slices.Sorted(maps.Keys(releases)) {
		parts := strings.Split(source, "/")
		if len(parts) != 3 || !strings.Contains(parts[0], ".") ||
			strings.ToLower(source) != source ||
			slices.ContainsFunc(
				parts,
				func(part string) bool { return !providerDirectoryName.MatchString(part) },
			) {
			slog.Error(
				"providers.release_source_invalid",
				"source",
				source,
				"err",
				errProviderAddress,
			)

			return fmt.Errorf("tofu.provider_releases source %q: %w", source, errProviderAddress)
		}

		if !pinRepositoryName.MatchString(releases[source]) {
			slog.Error(
				"providers.release_repository_invalid",
				"source",
				source,
				"err",
				errProviderRepository,
			)

			return fmt.Errorf(
				"tofu.provider_releases repository for %s: %w",
				source,
				errProviderRepository,
			)
		}
	}

	return nil
}

func providerReleaseAssetNames(source, tag, platform string) (string, string) {
	binary := "terraform-provider-" + path.Base(source)

	return binary + "_" + platform + ".tar.gz",
		binary + "_" + strings.TrimPrefix(tag, "v") + "_" + platform + ".zip"
}

func (selection providerReleaseSelection) row(
	releases map[string]string,
	platform string,
) (pinRow, error) {
	digest, hasPrefix := strings.CutPrefix(selection.Digest, "sha256:")
	validRelease := selection.PublishedAt.Unix() > 0 && selection.ReleaseID > 0
	validDigest := hasPrefix && pinSHA256Pattern.MatchString(digest)
	if releases[selection.Source] != selection.Repository || selection.Platform != platform ||
		!validRelease || !validDigest {
		slog.Error(
			"providers.release_selection_invalid",
			"source",
			selection.Source,
			"tag",
			selection.Tag,
			"err",
			errReleaseSelection,
		)

		return pinRow{}, fmt.Errorf("%s: %w", selection.Source, errReleaseSelection)
	}

	tarAsset, zipAsset := providerReleaseAssetNames(selection.Source, selection.Tag, platform)
	if selection.Asset != tarAsset && selection.Asset != zipAsset {
		return pinRow{}, fmt.Errorf(
			"%q for %s: %w",
			selection.Asset,
			selection.Source,
			errReleaseAssetName,
		)
	}

	row, err := parsePinRow([]string{
		selection.Source,
		selection.Repository,
		selection.Tag,
		fmt.Sprintf("0.%d.%d", selection.PublishedAt.Unix(), selection.ReleaseID),
		platform,
		selection.Asset,
		digest,
	})
	if err != nil {
		return pinRow{}, err
	}

	row.published = true

	return row, nil
}

func latestProviderRelease(
	ctx context.Context,
	source string,
	repository string,
	platform string,
) (providerReleaseSelection, error) {
	args := []string{
		"api",
		"--paginate",
		"--slurp",
		"repos/" + repository + "/releases?per_page=100",
	}
	command := exec.CommandContext(ctx, "gh", args...)
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = os.Stderr
	if err := procgroup.Run(command); err != nil {
		return providerReleaseSelection{}, providerInstallError(
			"list published GitHub releases for",
			repository,
			err,
		)
	}

	var pages [][]githubProviderRelease
	if err := json.Unmarshal(output.Bytes(), &pages); err != nil {
		slog.Error("providers.release_metadata_invalid", "repository", repository, "err", err)

		return providerReleaseSelection{}, fmt.Errorf(
			"decode GitHub releases for %s: %w",
			repository,
			err,
		)
	}

	var newest githubProviderRelease

	for _, page := range pages {
		for _, release := range page {
			if release.Draft || release.PublishedAt.IsZero() {
				continue
			}

			if release.PublishedAt.After(newest.PublishedAt) ||
				(release.PublishedAt.Equal(newest.PublishedAt) && release.ID > newest.ID) {
				newest = release
			}
		}
	}

	if newest.PublishedAt.IsZero() {
		return providerReleaseSelection{}, fmt.Errorf(
			"%s for %s: %w",
			repository,
			source,
			errReleaseNotPublished,
		)
	}

	slog.Debug(
		"providers.release_selected",
		"repository",
		repository,
		"tag",
		newest.Tag,
		"id",
		newest.ID,
	)

	return selectProviderArchive(source, repository, platform, newest)
}

func selectProviderArchive(
	source string,
	repository string,
	platform string,
	release githubProviderRelease,
) (providerReleaseSelection, error) {
	tarAsset, zipAsset := providerReleaseAssetNames(source, release.Tag, platform)
	for _, asset := range release.Assets {
		if asset.Name != tarAsset && asset.Name != zipAsset {
			continue
		}

		digest, ok := strings.CutPrefix(asset.Digest, "sha256:")
		if !ok || !pinSHA256Pattern.MatchString(digest) {
			slog.Error(
				"providers.release_digest_invalid",
				"repository",
				repository,
				"tag",
				release.Tag,
				"asset",
				asset.Name,
				"err",
				errReleaseAssetDigest,
			)

			return providerReleaseSelection{}, fmt.Errorf(
				"%s release %s archive %s: %w",
				repository,
				release.Tag,
				asset.Name,
				errReleaseAssetDigest,
			)
		}

		return providerReleaseSelection{
			Source:      source,
			Repository:  repository,
			Tag:         release.Tag,
			Asset:       asset.Name,
			Digest:      asset.Digest,
			Platform:    platform,
			PublishedAt: release.PublishedAt,
			ReleaseID:   release.ID,
		}, nil
	}

	return providerReleaseSelection{}, fmt.Errorf(
		"%s release %s on %s: %w. Expected %s or %s",
		repository,
		release.Tag,
		platform,
		errReleaseAssetUnavailable,
		tarAsset,
		zipAsset,
	)
}
