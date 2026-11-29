package retirement

import (
	"context"
	"errors"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/function/stdlib"
)

type backendEvaluator struct {
	module *module
	values map[string]cty.Value
	active map[string]bool
}

const (
	localName = "local"
	pathName  = "path"
)

// backendValues evaluates committed constants without host files or variables.
func (configuration *module) backendValues(ctx context.Context) (cty.Value, error) {
	attributes, diagnostics := configuration.backend.block.Body.JustAttributes()
	if diagnostics.HasErrors() {
		return cty.NilVal, errBackendSchema
	}

	evaluator := backendEvaluator{
		module: configuration,
		values: map[string]cty.Value{},
		active: map[string]bool{},
	}
	values := map[string]cty.Value{}

	for name, attribute := range attributes {
		value, err := evaluator.evaluate(ctx, attribute.Expr)
		if err != nil {
			return cty.NilVal, err
		}

		values[name] = value
	}

	return cty.ObjectVal(values), nil
}

func (evaluator *backendEvaluator) evaluate(
	ctx context.Context,
	expression hcl.Expression,
) (cty.Value, error) {
	for _, traversal := range expression.Variables() {
		if traversal.RootName() != localName {
			continue
		}

		if len(traversal) <= 1 {
			return cty.NilVal, errBackendConstant
		}

		name, valid := stepName(traversal[1])
		if !valid {
			return cty.NilVal, errBackendConstant
		}

		if err := evaluator.local(ctx, name); err != nil {
			return cty.NilVal, err
		}
	}

	value, diagnostics := expression.Value(&hcl.EvalContext{
		Variables: map[string]cty.Value{
			localName: cty.ObjectVal(evaluator.values),
			pathName: cty.ObjectVal(map[string]cty.Value{
				"root":   cty.StringVal("."),
				"module": cty.StringVal("."),
			}),
		},
		Functions: map[string]function.Function{
			"jsondecode": stdlib.JSONDecodeFunc,
			"file":       evaluator.fileFunction(ctx),
		},
	})
	// Diagnostics can include file contents or expression values.
	if diagnostics.HasErrors() || !value.IsWhollyKnown() || value.HasMark("sensitive") {
		return cty.NilVal, errBackendConstant
	}

	return value, nil
}

func (evaluator *backendEvaluator) local(ctx context.Context, name string) error {
	if _, resolved := evaluator.values[name]; resolved {
		return nil
	}

	expression := evaluator.module.locals[name]
	if expression == nil || evaluator.active[name] {
		return errBackendConstant
	}

	evaluator.active[name] = true
	defer delete(evaluator.active, name)
	value, err := evaluator.evaluate(ctx, expression)
	if err != nil {
		return err
	}

	evaluator.values[name] = value

	return nil
}

func (evaluator *backendEvaluator) fileFunction(ctx context.Context) function.Function {
	return function.New(&function.Spec{
		Params: []function.Parameter{{Name: pathName, Type: cty.String}},
		Type:   function.StaticReturnType(cty.String),
		Impl: func(arguments []cty.Value, _ cty.Type) (cty.Value, error) {
			filename := arguments[0].AsString()
			if path.IsAbs(filename) {
				return cty.NilVal, errBackendFile
			}

			filename = path.Join(evaluator.module.directory, filename)
			if filename == ".." || strings.HasPrefix(filename, "../") {
				return cty.NilVal, errBackendFile
			}

			file, exists := evaluator.module.snapshot.files[path.Dir(filename)][path.Base(filename)]
			if !exists {
				return cty.NilVal, errBackendFile
			}

			data, err := evaluator.module.snapshot.read(ctx, file)
			if err != nil || !utf8.Valid(data) {
				return cty.NilVal, errBackendFile
			}

			return cty.StringVal(string(data)), nil
		},
	})
}

// resolveBackend writes evaluated values instead of copying file dependencies.
func (configuration *module) resolveBackend(ctx context.Context) (*module, error) {
	values, err := configuration.backendValues(ctx)
	if err != nil {
		return nil, err
	}

	file := hclwrite.NewEmptyFile()
	terraform := file.Body().AppendNewBlock("terraform", nil)
	backend := terraform.Body().AppendNewBlock("backend", configuration.backend.block.Labels)

	for name, value := range values.AsValueMap() {
		backend.Body().SetAttributeValue(name, value)
	}

	resolved := *configuration
	resolved.backend = nil
	if err := resolved.parse("backend.tf", file.Bytes()); err != nil {
		return nil, err
	}

	return &resolved, nil
}

var (
	errBackendConstant = errors.New(
		"backend settings require static locals, file, or jsondecode expressions",
	)
	errBackendFile = errors.New(
		"backend files must be regular tracked files inside the reviewed tree",
	)
)
