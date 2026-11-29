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
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"
	"goodkind.io/configsctl/internal/procgroup"
	"goodkind.io/configsctl/internal/tofuargs"
	"goodkind.io/configsctl/internal/tofufiles"
)

var terraformSchema = &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "terraform"}}}

var providerModuleSchema = &hcl.BodySchema{
	Blocks: []hcl.BlockHeaderSchema{{Type: "module", LabelNames: []string{"name"}}},
}

var requiredProvidersSchema = &hcl.BodySchema{
	Blocks: []hcl.BlockHeaderSchema{{Type: "required_providers"}},
}

var (
	tofuProviderAddress      = regexp.MustCompile(`provider\[([^\]]+)\]`)
	errProviderSourceLiteral = errors.New("provider source must use a literal string")
)

type providerRequirements struct {
	sources   []string
	bootstrap bool
}

func requiredReleaseSources(
	ctx context.Context,
	request providerPreparation,
) (providerRequirements, error) {
	directories, err := providerModuleDirectories(ctx, request)
	if err != nil {
		return providerRequirements{}, err
	}

	if tofuargs.Subcommand(request.Args) != tofuInit ||
		tofuargs.BooleanArgument(request.Args, "backend", true) {
		if explicitBackendTransition(request.Args) {
			return bootstrapProviderSources(request), nil
		}

		return readOpenTofuProviderSources(ctx, request)
	}

	sources, err := configuredProviderSources(directories)

	return providerRequirements{
		sources:   mappedSources(sources, request.Releases),
		bootstrap: false,
	}, err
}

func explicitBackendTransition(args []string) bool {
	return tofuargs.Subcommand(args) == tofuInit &&
		(tofuargs.BooleanArgument(args, "reconfigure", false) ||
			tofuargs.BooleanArgument(args, "migrate-state", false) ||
			tofuargs.BooleanArgument(args, "force-copy", false))
}

func readOpenTofuProviderSources(
	ctx context.Context,
	request providerPreparation,
) (providerRequirements, error) {
	args := providerVariableArguments([]string{"providers", noColorOption}, request.Args)
	command := exec.CommandContext(ctx, "tofu", args...)
	command.Dir = request.Root
	command.Env = request.Environment
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := procgroup.RunGroup(command); err != nil {
		if backendNeedsInitialConfiguration(request, stderr.String()) && ctx.Err() == nil {
			return bootstrapProviderSources(request), nil
		}

		slog.Error("providers.requirements_failed", "workspace", request.Workspace, "err", err)

		return providerRequirements{}, fmt.Errorf(
			"read OpenTofu provider requirements: %w\n%s",
			err,
			strings.TrimSpace(stderr.String()),
		)
	}

	var sources []string

	for _, match := range tofuProviderAddress.FindAllStringSubmatch(stdout.String(), -1) {
		sources = append(sources, canonicalProviderSource(match[1]))
	}

	return providerRequirements{
		sources:   mappedSources(sources, request.Releases),
		bootstrap: false,
	}, nil
}

func bootstrapProviderSources(request providerPreparation) providerRequirements {
	slog.Info("providers.bootstrap", "workspace", request.Workspace)

	return providerRequirements{
		sources:   slices.Sorted(maps.Keys(request.Releases)),
		bootstrap: true,
	}
}

func backendNeedsInitialConfiguration(request providerPreparation, diagnostics string) bool {
	if !strings.Contains(diagnostics, "Backend initialization required") ||
		!strings.Contains(diagnostics, "Reason: Initial configuration of the requested backend") {
		return false
	}

	data := providerDataDirectory(request.Root, request.Environment)
	_, err := os.Lstat(filepath.Join(data, "terraform.tfstate"))

	return errors.Is(err, os.ErrNotExist)
}

func mappedSources(sources []string, releases map[string]string) []string {
	sources = slices.DeleteFunc(
		sources,
		func(source string) bool {
			_, configured := releases[source]

			return !configured
		},
	)
	slices.Sort(sources)

	return slices.Compact(sources)
}

func configuredProviderSources(directories []string) ([]string, error) {
	var sources []string

	for _, directory := range directories {
		blocks, err := tofufiles.Blocks(directory, terraformSchema)
		if err != nil {
			slog.Error("providers.declarations_read_failed", "directory", directory, "err", err)

			return nil, fmt.Errorf("read provider declarations: %w", err)
		}

		slices.SortStableFunc(blocks, compareProviderDeclarations)
		module := make(map[string]string)

		for _, block := range blocks {
			if err := collectRequiredProviders(block, module); err != nil {
				return nil, err
			}
		}

		sources = slices.AppendSeq(sources, maps.Values(module))
	}

	return sources, nil
}

func compareProviderDeclarations(first, second *hcl.Block) int {
	firstPath, secondPath := first.DefRange.Filename, second.DefRange.Filename
	if isProviderOverride(firstPath) != isProviderOverride(secondPath) {
		if isProviderOverride(firstPath) {
			return 1
		}

		return -1
	}

	return strings.Compare(firstPath, secondPath)
}

func isProviderOverride(path string) bool {
	name := strings.TrimSuffix(filepath.Base(path), ".json")
	stem := strings.TrimSuffix(name, filepath.Ext(name))

	return stem == "override" || strings.HasSuffix(stem, "_override")
}

func collectRequiredProviders(terraform *hcl.Block, required map[string]string) error {
	content, _, diagnostics := terraform.Body.PartialContent(requiredProvidersSchema)
	if diagnostics.HasErrors() {
		slog.Error("providers.requirements_parse_failed", "err", diagnostics.Error())

		return fmt.Errorf("read required providers: %w", diagnostics)
	}

	for _, block := range content.Blocks {
		attributes, diagnostics := block.Body.JustAttributes()
		if diagnostics.HasErrors() {
			slog.Error("providers.requirements_read_failed", "err", diagnostics.Error())

			return fmt.Errorf("read provider requirements: %w", diagnostics)
		}

		for name, attribute := range attributes {
			// The source field must be a literal. Other fields can contain traversals.
			source := "hashicorp/" + name
			if fields, diagnostics := hcl.ExprMap(attribute.Expr); !diagnostics.HasErrors() {
				for _, pair := range fields {
					key, diagnostics := pair.Key.Value(nil)
					if diagnostics.HasErrors() || !key.RawEquals(cty.StringVal("source")) {
						continue
					}

					value, diagnostics := pair.Value.Value(nil)
					if diagnostics.HasErrors() || value.IsNull() ||
						!value.Type().Equals(cty.String) {
						return fmt.Errorf("%s: %w", attribute.Range, errProviderSourceLiteral)
					}

					source = value.AsString()
				}
			}

			required[name] = canonicalProviderSource(source)
		}
	}

	return nil
}

func canonicalProviderSource(source string) string {
	source = strings.ToLower(source)
	if strings.Count(source, "/") == 1 {
		return "registry.opentofu.org/" + source
	}

	return source
}

func providerModuleDirectories(ctx context.Context, request providerPreparation) ([]string, error) {
	root := request.Root
	modules, err := tofufiles.Blocks(root, providerModuleSchema)
	if err != nil {
		return nil, fmt.Errorf("read module declarations: %w", err)
	}

	if len(modules) == 0 {
		return []string{root}, nil
	}

	get := tofuargs.Subcommand(request.Args) != tofuInit ||
		tofuargs.BooleanArgument(request.Args, "get", true)
	if get {
		if err := resolveProviderModules(ctx, request); err != nil {
			return nil, err
		}
	}

	if request.Installed && request.CheckModules != nil {
		if err := request.CheckModules(
			ctx,
			[]string{"providers"},
			request.Environment,
		); err != nil {
			return nil, err
		}
	}

	path := filepath.Join(
		providerDataDirectory(root, request.Environment),
		"modules",
		"modules.json",
	)
	data, err := os.ReadFile(path)
	if err != nil {
		slog.Error("providers.module_manifest_read_failed", "err", err)
		if !get && errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf(
				"run init without -get=false to create the module manifest: %w",
				err,
			)
		}

		return nil, fmt.Errorf("read module resolutions for GitHub provider selection: %w", err)
	}

	var manifest struct {
		Modules []struct {
			Directory string `json:"Dir"`
		} `json:"Modules"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		slog.Error("providers.module_manifest_decode_failed", "err", err)

		return nil, fmt.Errorf("decode module resolutions for GitHub provider selection: %w", err)
	}

	directories := []string{root}

	for _, module := range manifest.Modules {
		if module.Directory != "" {
			directories = append(directories, workspacePath(root, module.Directory))
		}
	}

	return slices.Compact(slices.Sorted(slices.Values(directories))), nil
}

func resolveProviderModules(ctx context.Context, request providerPreparation) error {
	args := providerVariableArguments([]string{"get", noColorOption}, request.Args)
	if request.CheckModules != nil {
		if err := request.CheckModules(ctx, args, request.Environment); err != nil {
			return err
		}
	}

	command := exec.CommandContext(ctx, "tofu", args...)
	command.Dir, command.Env = request.Root, request.Environment
	command.Stdout, command.Stderr = os.Stderr, os.Stderr
	if err := procgroup.RunGroup(command); err != nil {
		slog.Error("providers.module_resolution_failed", "err", err)

		return fmt.Errorf("resolve modules for GitHub provider selection: %w", err)
	}

	return nil
}

func providerVariableArguments(command, args []string) []string {
	for index, argument := range args {
		flag, _, assigned := strings.Cut(strings.TrimLeft(argument, "-"), "=")
		if !strings.HasPrefix(argument, "-") || (flag != "var" && flag != "var-file") {
			continue
		}

		command = append(command, argument)
		if !assigned && index+1 < len(args) {
			command = append(command, args[index+1])
		}
	}

	return command
}

func providerOption(args []string, name string) string {
	var value string

	for index, argument := range args {
		if argument == "--" {
			break
		}

		flag, assigned, hasValue := strings.Cut(strings.TrimLeft(argument, "-"), "=")
		if strings.HasPrefix(argument, "-") && flag == name {
			value = assigned
			if !hasValue && index+1 < len(args) {
				value = args[index+1]
			}
		}
	}

	return value
}

func providerDataDirectory(root string, environment []string) string {
	if data := environmentValue(environment, "TF_DATA_DIR"); data != "" {
		return workspacePath(root, data)
	}

	return filepath.Join(root, ".terraform")
}

func workspacePath(workspace, path string) string {
	if filepath.IsAbs(path) {
		return path
	}

	return filepath.Join(workspace, path)
}

func environmentValue(environment []string, name string) string {
	for _, assignment := range slices.Backward(environment) {
		key, value, _ := strings.Cut(assignment, "=")
		if key == name {
			return value
		}
	}

	return ""
}

const providerConfigVariable = "TF_CLI_CONFIG_FILE"

const tofuInit = "init"

const noColorOption = "-no-color"
