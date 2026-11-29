package retirement

import (
	"context"
	"maps"
	"slices"

	"goodkind.io/configsctl/internal/tofufiles"
)

// unchanged skips module resolution when both trees declare the same calls,
// backend configuration and removed addresses. This also covers external
// module sources that neither commit changes.
func unchanged(ctx context.Context, base, head *snapshot) bool {
	dirs := map[string]bool{}

	for dir := range base.files {
		dirs[dir] = true
	}

	for dir := range head.files {
		dirs[dir] = true
	}

	for dir := range dirs {
		baseFiles := activeFiles(base.files[dir])
		headFiles := activeFiles(head.files[dir])
		left, understood := comparableModule(ctx, base, dir, len(baseFiles))
		if !understood {
			return false
		}

		right, understood := comparableModule(ctx, head, dir, len(headFiles))
		if !understood {
			return false
		}

		if !maps.Equal(left.removed, right.removed) || !maps.Equal(left.calls, right.calls) ||
			!sameBackend(ctx, left, right) {
			return false
		}
	}

	return true
}

func activeFiles(files map[string]treeFile) map[string]treeFile {
	names := map[string]bool{}

	for name := range files {
		names[name] = true
	}

	active := map[string]treeFile{}

	for name, file := range files {
		if tofufiles.Active(name, names) {
			active[name] = file
		}
	}

	return active
}

func comparableModule(ctx context.Context, s *snapshot, dir string, count int) (*module, bool) {
	if count == 0 {
		return &module{}, true
	}

	m, err := s.load(ctx, dir)

	return m, err == nil
}

func sameBackend(ctx context.Context, left, right *module) bool {
	if left.backend == nil || right.backend == nil {
		return left.backend == right.backend
	}

	if !slices.Equal(left.backend.block.Labels, right.backend.block.Labels) {
		return false
	}

	baseValues, err := left.backendValues(ctx)
	if err != nil {
		return false
	}

	headValues, err := right.backendValues(ctx)
	if err != nil {
		return false
	}

	return baseValues.RawEquals(headValues)
}
