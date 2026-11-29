package providerreleases

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"
	"goodkind.io/configsctl/internal/tofufiles"
)

var terraformSchema = &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "terraform"}}}

var providerModuleSchema = &hcl.BodySchema{
	Blocks: []hcl.BlockHeaderSchema{{Type: "module", LabelNames: []string{"name"}}},
}

var requiredProvidersSchema = &hcl.BodySchema{
	Blocks: []hcl.BlockHeaderSchema{{Type: "required_providers"}},
}

func requiredReleaseSources(ctx context.Context, request providerPreparation) ([]string, error) {
	directories, err := providerModuleDirectories(ctx, request)
	if err != nil {
		return nil, err
	}

	required := make(map[string]bool)

	for _, directory := range directories {
		blocks, err := tofufiles.Blocks(directory, terraformSchema)
		if err != nil {
			return nil, err
		}

		for _, block := range blocks {
			if err := collectRequiredProviders(block, required); err != nil {
				return nil, err
			}
		}
	}

	var selected []string

	for source := range request.Releases {
		if required[source] {
			selected = append(selected, source)
		}
	}

	slices.Sort(selected)

	return selected, nil
}

func collectRequiredProviders(terraform *hcl.Block, required map[string]bool) error {
	content, _, diagnostics := terraform.Body.PartialContent(requiredProvidersSchema)
	if diagnostics.HasErrors() {
		return fmt.Errorf("read required providers: %w", diagnostics)
	}

	for _, block := range content.Blocks {
		attributes, diagnostics := block.Body.JustAttributes()
		if diagnostics.HasErrors() {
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
						return fmt.Errorf(
							"%s must declare a literal provider source",
							attribute.Range,
						)
					}

					source = value.AsString()
				}
			}

			required[canonicalProviderSource(source)] = true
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
		return nil, err
	}

	if len(modules) == 0 {
		return []string{root}, nil
	}

	args := providerVariableArguments([]string{"get", "-no-color"}, request.Args)
	if err := request.Run(ctx, args, request.Environment); err != nil {
		return nil, fmt.Errorf("resolve modules for GitHub provider selection: %w", err)
	}

	path := filepath.Join(
		providerDataDirectory(root, request.Environment),
		"modules",
		"modules.json",
	)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read module resolutions for GitHub provider selection: %w", err)
	}

	var manifest struct {
		Modules []struct {
			Directory string `json:"Dir"`
		}
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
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
	for index := len(environment) - 1; index >= 0; index-- {
		key, value, _ := strings.Cut(environment[index], "=")
		if key == name {
			return value
		}
	}

	return ""
}

const providerConfigVariable = "TF_CLI_CONFIG_FILE"

const tofuInit = "init"
