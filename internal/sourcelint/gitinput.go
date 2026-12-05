// Pull request CI reads two Git trees directly. Both trees contain committed
// source, including Terraform modules and checked-in templates. A reviewer can
// reproduce a finding without fetching providers or connecting to a backend.

package sourcelint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	gitExecutable = "git"
	gitFileMode   = "100"
	gitBlobFields = 3
)

var (
	errHygieneBase = errors.New("supply a Git base revision")
	errHygieneRoot = errors.New("set a Terraform source directory inside this repository")
	errGitBlob     = errors.New("invalid Git blob")
)

// Hygiene returns findings introduced between a base revision and HEAD.
//
// Pass a repository-relative directory. Supply a GitHub owner to enable its
// artifact release checks. An empty owner leaves release checks disabled.
//
// Example:
//
//	findings, err := Hygiene(ctx, "opentofu", "origin/main", "example")
//	// If both revisions omit a purpose comment in network.tf,
//	// findings does not include that omission.
func Hygiene(ctx context.Context, root, base, owner string) ([]HygieneFinding, error) {
	if base == "" {
		return nil, errHygieneBase
	}

	root = filepath.ToSlash(filepath.Clean(root))
	if !filepath.IsLocal(root) {
		return nil, errHygieneRoot
	}

	base, err := resolveHygieneRevision(ctx, base)
	if err != nil {
		return nil, err
	}

	head, err := resolveHygieneRevision(ctx, "HEAD")
	if err != nil {
		return nil, err
	}

	before, err := readHygieneTree(ctx, root, base)
	if err != nil {
		return nil, err
	}

	after, err := readHygieneTree(ctx, root, head)
	if err != nil {
		return nil, err
	}

	renames, err := hygieneRenames(ctx, root, base, head)
	if err != nil {
		return nil, err
	}

	return compareHygiene(before, after, renames, owner)
}

func resolveHygieneRevision(ctx context.Context, revision string) (string, error) {
	arguments := []string{"rev-parse", "--verify", "--end-of-options", revision + "^{commit}"}
	result, err := exec.CommandContext(ctx, gitExecutable, arguments...).Output()
	if err != nil {
		slog.Error("Git revision lookup failed", "revision", revision, "err", err)

		return "", fmt.Errorf("read Git revision %q: %w", revision, err)
	}

	return strings.TrimSpace(string(result)), nil
}

func readHygieneTree(ctx context.Context, root, revision string) (map[string][]byte, error) {
	list, err := exec.CommandContext(
		ctx,
		gitExecutable,
		"ls-tree",
		"-r",
		"-z",
		revision,
		"--",
		root,
	).Output()
	if err != nil {
		slog.Error("Git source listing failed", "revision", revision, "err", err)

		return nil, fmt.Errorf("list committed Terraform source: %w", err)
	}

	files := make(map[string][]byte)
	var paths []string
	var hashes strings.Builder

	for entry := range strings.SplitSeq(string(list), "\x00") {
		metadata, name, found := strings.Cut(entry, "\t")
		fields := strings.Fields(metadata)
		if !found || len(fields) != gitBlobFields || !strings.HasPrefix(fields[0], gitFileMode) ||
			!hygieneSource(name) {
			continue
		}

		paths = append(paths, name)
		fmt.Fprintln(&hashes, fields[2])
	}

	command := exec.CommandContext(ctx, gitExecutable, "cat-file", "--batch")
	command.Stdin = strings.NewReader(hashes.String())
	result, err := command.Output()
	if err != nil {
		slog.Error("Git source read failed", "revision", revision, "err", err)

		return nil, fmt.Errorf("read committed Terraform source: %w", err)
	}

	for _, name := range paths {
		header, remainder, found := bytes.Cut(result, []byte("\n"))
		fields := strings.Fields(string(header))
		if !found || len(fields) != gitBlobFields || fields[1] != "blob" {
			return nil, fmt.Errorf("read %s: %w", name, errGitBlob)
		}

		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(remainder) || remainder[size] != '\n' {
			return nil, fmt.Errorf("read byte count for %s: %w", name, errGitBlob)
		}

		files[name] = remainder[:size]
		result = remainder[size+1:]
	}

	return files, nil
}

func hygieneRenames(ctx context.Context, root, base, head string) (map[string]string, error) {
	result, err := exec.CommandContext(
		ctx,
		gitExecutable,
		"diff",
		"--name-status",
		"--diff-filter=R",
		"--find-renames",
		"-z",
		base,
		head,
		"--",
		root,
	).Output()
	if err != nil {
		slog.Error("Git rename detection failed", "base", base, "head", head, "err", err)

		return nil, fmt.Errorf("read Git source renames: %w", err)
	}

	fields := strings.Split(strings.TrimSuffix(string(result), "\x00"), "\x00")
	renames := make(map[string]string)

	for i := 0; i+2 < len(fields); i += 3 {
		renames[fields[i+1]] = fields[i+2]
	}

	return renames, nil
}
