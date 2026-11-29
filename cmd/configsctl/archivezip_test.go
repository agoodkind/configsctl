package main_test

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const zipProviderPayload = "provider ZIP test payload"

type zipProviderEntry struct {
	name string
	body string
	mode os.FileMode
}

func providerZIP(t *testing.T, entries ...zipProviderEntry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)

	for _, entry := range entries {
		header := zip.FileHeader{Name: entry.name, Method: zip.Store}
		header.SetMode(entry.mode)
		member, err := writer.CreateHeader(&header)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := member.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	return buffer.Bytes()
}

func versionedProviderMember() string {
	return pveguestBinary + "_v" + assignedVersion
}

func zipProviderAsset() string {
	return pveguestBinary + "_" + assignedVersion + "_" + hostPlatformName() + ".zip"
}

func explicitProviderPin(asset string, archive []byte) string {
	return strings.Join(
		[]string{
			pveguestSource,
			pveguestRepo,
			"zip-release",
			assignedVersion,
			hostPlatformName(),
			asset,
			digestOf(archive),
		},
		" ",
	)
}

func cachedZIPFixture(t *testing.T, archive []byte) (installFixture, string) {
	t.Helper()
	fixture := newInstallFixture(t)
	asset := zipProviderAsset()
	archivePath := filepath.Join(fixture.archives, pveguestBinary, "zip-release", asset)
	if err := os.MkdirAll(filepath.Dir(archivePath), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(archivePath, archive, 0o600); err != nil {
		t.Fatal(err)
	}

	return fixture, fixture.pin(t, "providers.pin", explicitProviderPin(asset, archive))
}

func TestProvidersInstallZIPPreservesBinaryAndIgnoresREADME(t *testing.T) {
	archive := providerZIP(
		t,
		zipProviderEntry{name: "README.md", body: "package documentation", mode: 0o644},
		zipProviderEntry{name: versionedProviderMember(), body: zipProviderPayload, mode: 0o755},
	)
	fixture, pin := cachedZIPFixture(t, archive)
	requireSuccess(t, fixture.install(t, pin), "providers", "install")
	requirePackageHoldsOnlyTheBinary(t, fixture, assignedVersion)
	target := fixture.target(assignedVersion)
	content, err := os.ReadFile(target)
	if err != nil || string(content) != zipProviderPayload {
		t.Fatalf("installed binary differs: %v", err)
	}

	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}

	requireSuccess(t, fixture.install(t, pin), "providers", "install")
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}

	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("reinstall replaced the installed binary")
	}

	if after.Mode().Perm()&0o111 == 0 {
		t.Fatal("installed binary is not executable")
	}

	requireStagingEmpty(t, fixture)
	requireArchiveStagingEmpty(t, fixture)
}

func TestProvidersInstallZIPRejectsInvalidMembers(t *testing.T) {
	member := versionedProviderMember()

	cases := map[string]struct {
		entries []zipProviderEntry
		want    string
	}{
		"wrong version": {
			[]zipProviderEntry{
				{name: pveguestBinary + "_v9.9.9", body: zipProviderPayload, mode: 0o755},
			},
			"does not contain the member",
		},
		"traversal": {
			[]zipProviderEntry{{name: "../" + member, body: zipProviderPayload, mode: 0o755}},
			"does not contain the member",
		},
		"symlink": {
			[]zipProviderEntry{{name: member, body: "elsewhere", mode: os.ModeSymlink | 0o777}},
			"not a regular file",
		},
		"duplicate": {
			[]zipProviderEntry{
				{name: member, body: zipProviderPayload, mode: 0o755},
				{name: "./" + member, body: zipProviderPayload, mode: 0o755},
			},
			"duplicate provider members",
		},
	}
	for name, test := range cases {
		t.Run(
			name,
			func(t *testing.T) {
				fixture, pin := cachedZIPFixture(t, providerZIP(t, test.entries...))
				requireFailure(t, fixture.install(t, pin), test.want)
				requireNoFile(t, fixture.target(assignedVersion))
				requireStagingEmpty(t, fixture)
			},
		)
	}
}

func TestProvidersInstallZIPRejectsCorruptCRCAndOversize(t *testing.T) {
	valid := providerZIP(
		t,
		zipProviderEntry{name: versionedProviderMember(), body: zipProviderPayload, mode: 0o755},
	)
	corrupt := bytes.Clone(valid)
	payloadOffset := bytes.Index(corrupt, []byte(zipProviderPayload))
	if payloadOffset < 0 {
		t.Fatal("ZIP fixture does not contain stored payload")
	}

	corrupt[payloadOffset] ^= 1
	oversize := bytes.Clone(valid)
	directoryOffset := bytes.Index(oversize, []byte("PK\x01\x02"))
	if directoryOffset < 0 {
		t.Fatal("ZIP fixture lacks a central directory")
	}

	const uncompressedSizeOffset = 24
	binary.LittleEndian.PutUint32(oversize[directoryOffset+uncompressedSizeOffset:], (1<<30)+1)

	for name, test := range map[string]struct {
		archive []byte
		want    string
	}{
		"CRC":  {corrupt, "checksum error"},
		"size": {oversize, "archive member exceeds"},
	} {
		t.Run(
			name,
			func(t *testing.T) {
				fixture, pin := cachedZIPFixture(t, test.archive)
				requireFailure(t, fixture.install(t, pin), test.want)
				requireNoFile(t, fixture.target(assignedVersion))
				requireStagingEmpty(t, fixture)
			},
		)
	}
}

func TestProvidersInstallRefusesUnsafeExplicitAssets(t *testing.T) {
	for _, asset := range []string{
		"../provider.zip",
		"dir/provider.zip",
		"provider*.zip",
		"provider?.zip",
		"provider.zip/other",
		"provider.exe",
		"/provider.zip",
	} {
		t.Run(
			asset,
			func(t *testing.T) {
				fixture := newInstallFixture(t)
				pin := fixture.pin(t, "providers.pin", explicitProviderPin(asset, nil))
				requireFailure(
					t,
					fixture.install(t, pin),
					"archive name must be a single ZIP or tar.gz filename",
				)
				requireNoFile(t, fixture.mirror)
			},
		)
	}
}

func TestProvidersInstallZIPRefusesDigestMismatch(t *testing.T) {
	archive := providerZIP(
		t,
		zipProviderEntry{name: versionedProviderMember(), body: zipProviderPayload, mode: 0o755},
	)
	fixture, _ := cachedZIPFixture(t, archive)
	line := strings.Replace(
		explicitProviderPin(zipProviderAsset(), archive),
		digestOf(archive),
		zeroDigest,
		1,
	)
	pin := fixture.pin(t, "wrong-digest.pin", line)
	requireFailure(t, fixture.install(t, pin), "archive SHA-256 differs from pinned value")
	requireNoFile(t, fixture.target(assignedVersion))
}

func TestProvidersInstallZIPDownloadsExplicitAsset(t *testing.T) {
	archive := providerZIP(
		t,
		zipProviderEntry{name: versionedProviderMember(), body: zipProviderPayload, mode: 0o755},
	)
	fixture := newInstallFixture(t)
	source := filepath.Join(fixture.dir, "source.zip")
	if err := os.WriteFile(source, archive, 0o600); err != nil {
		t.Fatal(err)
	}

	helper, err := os.ReadFile(filepath.Join("testdata", "provider-download.sh"))
	if err != nil {
		t.Fatal(err)
	}

	binDir := filepath.Join(fixture.dir, "bin")
	if err := os.Mkdir(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(binDir, "gh"), helper, 0o755); err != nil {
		t.Fatal(err)
	}

	fixture.path = binDir + string(os.PathListSeparator) + os.Getenv("PATH")
	fixture.extraEnvironment = []string{
		"CONFIGS_TEST_EXPECTED_ASSET=" + zipProviderAsset(),
		"CONFIGS_TEST_SOURCE_ARCHIVE=" + source,
	}
	pin := fixture.pin(t, "providers.pin", explicitProviderPin(zipProviderAsset(), archive))
	requireSuccess(t, fixture.install(t, pin), "providers", "install")
	requirePackageHoldsOnlyTheBinary(t, fixture, assignedVersion)
	cached, err := os.ReadFile(
		filepath.Join(fixture.archives, pveguestBinary, "zip-release", zipProviderAsset()),
	)
	if err != nil || !bytes.Equal(cached, archive) {
		t.Fatalf("download cache differs from expected asset: %v", err)
	}

	requireStagingEmpty(t, fixture)
	requireArchiveStagingEmpty(t, fixture)
}
