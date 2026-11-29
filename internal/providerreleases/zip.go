package providerreleases

import (
	"archive/zip"
	"errors"
)

var (
	errArchiveMemberType    = errors.New("archive member is not a regular file")
	errArchiveMemberSize    = errors.New("archive member exceeds the size limit")
	errArchiveMemberMissing = errors.New("archive does not contain the member")
)

func extractZipCandidate(archivePath, binaryName, runDir string) (string, string, error) {
	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		return "", "", providerInstallError("open the ZIP archive", archivePath, err)
	}
	defer archive.Close()

	var selected *zip.File

	for _, member := range archive.File {
		if member.Name != binaryName && member.Name != "./"+binaryName {
			continue
		}

		if selected != nil {
			return "", "", providerInstallError(
				"select the provider member",
				archivePath,
				errDuplicateProviderMembers,
			)
		}

		if !member.Mode().IsRegular() {
			return "", "", providerInstallError(
				"validate the provider member type",
				binaryName,
				errArchiveMemberType,
			)
		}

		if member.UncompressedSize64 > maxBinaryBytes {
			return "", "", providerInstallError(
				"validate the provider member size",
				binaryName,
				errArchiveMemberSize,
			)
		}

		selected = member
	}

	if selected == nil {
		return "", "", providerInstallError(
			"find the provider member",
			binaryName,
			errArchiveMemberMissing,
		)
	}

	reader, err := selected.Open()
	if err != nil {
		return "", "", providerInstallError("open the provider ZIP member", archivePath, err)
	}
	defer reader.Close()

	// Reading through EOF verifies the ZIP member checksum.
	return writeCandidate(reader, runDir, binaryName)
}
