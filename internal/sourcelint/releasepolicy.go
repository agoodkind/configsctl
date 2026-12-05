// Configs CI supplies its GitHub owner to check first-party artifact references.
// For example, a PR for owner example gets this result for its tool image.
//
//	ghcr.io/example/tool:1.2.3   Report a fixed release
//	ghcr.io/example/tool:latest Accept a published release tag
//	ghcr.io/other/tool:1.2.3     Leave third-party version selection alone

package sourcelint

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

const providerReleaseURLParts = 6

var exactProviderVersion = regexp.MustCompile(
	`^=?\s*v?[0-9]+\.[0-9]+\.[0-9]+(?:[-+][a-zA-Z0-9.+-]+)?$`,
)

func (scan *hygieneScan) checkProviderReleases(body *hclsyntax.Body) {
	for _, attribute := range body.Attributes {
		object, ok := attribute.Expr.(*hclsyntax.ObjectConsExpr)
		if !ok {
			continue
		}

		var source string
		var version hclsyntax.Expression

		for _, item := range object.Items {
			key := literalString(item.KeyExpr)
			if key == "source" {
				source = literalString(item.ValueExpr)
			}

			if key == "version" {
				version = item.ValueExpr
			}
		}

		sourceParts := strings.Split(source, "/")
		if scan.owner == "" || len(sourceParts) < 2 ||
			!strings.EqualFold(sourceParts[len(sourceParts)-2], scan.owner) ||
			version == nil ||
			!exactProviderVersion.MatchString(strings.TrimSpace(literalString(version))) {
			continue
		}

		scan.add(
			version.Range(),
			hygieneRelease,
			source+"/"+literalString(version),
			"Use published release selection for this provider and declare a compatible version range",
			true,
		)
	}
}

func (scan *hygieneScan) checkAssetReleases(filename string, text []byte) {
	format := hygieneFormat(filename)
	if format != ".yaml" && format != ".yml" {
		return
	}

	offset := 0

	for index, line := range strings.Split(string(text), "\n") {
		if value := imageSetting.FindStringSubmatch(line); value != nil {
			position := hcl.Pos{Line: index + 1, Column: 1, Byte: offset}
			scan.checkRelease(
				hcl.Range{Filename: filename, Start: position, End: position},
				"image",
				value[1],
			)
		}

		offset += len(line) + 1
	}
}

func (scan *hygieneScan) checkRelease(location hcl.Range, address, value string) {
	if scan.owner == "" {
		return
	}

	if repository, pinned := pinnedOwnerImage(scan.owner, value); pinned {
		scan.add(
			location,
			hygieneRelease,
			address+"/"+value,
			fmt.Sprintf("Use %s:latest to select a published image release", repository),
			true,
		)
	}

	release, err := url.Parse(value)
	if err != nil || !strings.EqualFold(release.Host, "github.com") {
		return
	}

	parts := strings.Split(strings.Trim(release.Path, "/"), "/")
	if len(parts) < providerReleaseURLParts || !strings.EqualFold(parts[0], scan.owner) ||
		parts[2] != "releases" ||
		parts[3] != "download" {
		return
	}

	scan.add(
		location,
		hygieneRelease,
		address+"/"+value,
		"Use GitHub's releases/latest/download URL or resolve the latest published release",
		true,
	)
}

func pinnedOwnerImage(owner, value string) (string, bool) {
	if strings.ContainsAny(value, " \t\n\r\"'") {
		return "", false
	}

	reference, digest, _ := strings.Cut(value, "@")
	path := strings.Split(reference, "/")
	if len(path) != 3 || (path[0] != "ghcr.io" && path[0] != "docker.io") ||
		!strings.EqualFold(path[1], owner) {
		return "", false
	}

	name, tag, _ := strings.Cut(path[2], ":")
	if name == "" || digest == "" && (tag == "" || tag == "latest") {
		return "", false
	}

	return strings.Join([]string{path[0], path[1], name}, "/"), true
}
