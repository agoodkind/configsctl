// CI checks Terraform files in both revisions of a pull request.
// A finding blocks review only when it appears in proposed source and has no
// matching finding in base source.
//
//	Base   network.tf:8    vmid override
//	Head   network.tf:20   Same finding after lines moved
//	Head   storage.tf:1    Missing purpose comment in a new file
//	Result                 Report storage.tf only

package sourcelint

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

type terraformBlock string

type terraformFunction string

const (
	mergeFunction               terraformFunction = "merge"
	yamlEncodeFunction          terraformFunction = "yamlencode"
	jsonEncodeFunction          terraformFunction = "jsonencode"
	minimumRepeatedLiterals                       = 2
	localsBlock                 terraformBlock    = "locals"
	hygieneModuleBlock          terraformBlock    = moduleBlock
	hygieneOutputBlock          terraformBlock    = outputBlock
	traversalPrefixLength                         = 2
	traversalModuleOutputLength                   = 3

	hygieneComment  = "purpose_comment"
	hygieneWording  = "comment_wording"
	hygienePayload  = "inline_configuration"
	hygieneMerge    = "merge_key_override"
	hygieneLiteral  = "repeated_source_literal"
	hygieneRelease  = "release_selection"
	hygieneKeyDepth = 24
)

// HygieneFinding tells a reviewer which rule fired, where, and how to fix it.
type HygieneFinding struct {
	Location hcl.Range
	Rule     string
	Message  string
	Blocking bool
	identity string
}

type hygieneIdentity struct {
	file string
	rule string
	key  string
}

type resolvedExpression struct {
	directory string
	value     hclsyntax.Expression
	selection hcl.Traversal
}

type hygieneModule struct {
	locals  map[string]hclsyntax.Expression
	outputs map[string]hclsyntax.Expression
	modules map[string]string
}

type hygieneScan struct {
	owner   string
	modules map[string]hygieneModule
	literal sourceRules
	results []HygieneFinding
}

func compareHygiene(
	base map[string][]byte,
	head map[string][]byte,
	renames map[string]string,
	owner string,
) ([]HygieneFinding, error) {
	before, err := scanHygiene(base, owner)
	if err != nil {
		return nil, err
	}

	after, err := scanHygiene(head, owner)
	if err != nil {
		return nil, err
	}

	// Match each finding once. If a PR adds a second occurrence, an existing
	// occurrence cannot cover both.
	existing := make(map[hygieneIdentity]int)

	for _, finding := range before {
		file := finding.Location.Filename
		if rename, ok := renames[file]; ok {
			file = rename
		}

		existing[hygieneIdentity{file: file, rule: finding.Rule, key: finding.identity}]++
	}

	var result []HygieneFinding

	for _, finding := range after {
		key := hygieneIdentity{
			file: finding.Location.Filename,
			rule: finding.Rule,
			key:  finding.identity,
		}
		if existing[key] > 0 {
			existing[key]--

			continue
		}

		result = append(result, finding)
	}

	return result, nil
}

func scanHygiene(files map[string][]byte, owner string) ([]HygieneFinding, error) {
	scan := hygieneScan{
		owner:   owner,
		modules: make(map[string]hygieneModule),
		literal: sourceRules{
			literals:         make(map[string]map[string][]hcl.Range),
			findings:         nil,
			scripts:          nil,
			originalLocation: nil,
		},
		results: nil,
	}
	bodies := make(map[string]*hclsyntax.Body)

	for filename, text := range files {
		if !hygieneHCL(filename) {
			continue
		}

		parsed, diagnostics := hclsyntax.ParseConfig(text, filename, hcl.InitialPos)
		if diagnostics.HasErrors() {
			return nil, sourceParseError(filename, diagnostics)
		}

		body, ok := parsed.Body.(*hclsyntax.Body)
		if !ok {
			return nil, sourceParseErrorAt(filename, hcl.InitialPos)
		}

		bodies[filename] = body
		scan.indexModule(path.Dir(filename), body)
	}

	for filename, text := range files {
		body := bodies[filename]
		scan.checkComments(filename, text, body != nil)
		if body != nil {
			scan.checkBody(filename, "", body)

			continue
		}

		scan.checkAssetReleases(filename, text)
	}

	scan.reportLiterals()
	slices.SortFunc(
		scan.results,
		func(a, b HygieneFinding) int {
			return cmp.Or(
				cmp.Compare(a.Location.Filename, b.Location.Filename),
				cmp.Compare(a.Location.Start.Byte, b.Location.Start.Byte),
				cmp.Compare(a.Rule, b.Rule),
				cmp.Compare(a.identity, b.identity),
			)
		},
	)

	return scan.results, nil
}

func (scan *hygieneScan) add(location hcl.Range, rule, key, message string, blocking bool) {
	scan.results = append(
		scan.results,
		HygieneFinding{
			Location: location,
			Rule:     rule,
			Message:  message,
			Blocking: blocking,
			identity: key,
		},
	)
}

func (scan *hygieneScan) indexModule(directory string, body *hclsyntax.Body) {
	module, found := scan.modules[directory]
	if !found {
		module = hygieneModule{
			locals:  make(map[string]hclsyntax.Expression),
			outputs: make(map[string]hclsyntax.Expression),
			modules: make(map[string]string),
		}
	}

	for _, block := range body.Blocks {
		switch terraformBlock(block.Type) {
		case localsBlock:
			for name, attribute := range block.Body.Attributes {
				module.locals[name] = attribute.Expr
			}
		case hygieneOutputBlock:
			if value := block.Body.Attributes["value"]; value != nil && len(block.Labels) == 1 {
				module.outputs[block.Labels[0]] = value.Expr
			}
		case hygieneModuleBlock:
			if source := block.Body.Attributes["source"]; source != nil && len(block.Labels) == 1 {
				value := literalString(source.Expr)
				if strings.HasPrefix(value, "./") || strings.HasPrefix(value, "../") {
					module.modules[block.Labels[0]] = path.Join(directory, value)
				}
			}
		}
	}

	scan.modules[directory] = module
}

func (scan *hygieneScan) checkBody(filename, address string, body *hclsyntax.Body) {
	for name, attribute := range body.Attributes {
		scan.checkExpression(filename, address+"/"+name, name, attribute.Expr)
		if !skipField("", name) && name != "description" {
			scan.literal.expression(attribute.Expr, path.Dir(filename), serviceField(name))
		}
	}

	for _, block := range body.Blocks {
		if block.Type == "required_providers" {
			scan.checkProviderReleases(block.Body)
		}

		scan.checkBody(
			filename,
			address+"/"+block.Type+"/"+strings.Join(block.Labels, "/"),
			block.Body,
		)
	}
}

func (scan *hygieneScan) checkExpression(
	filename string,
	address string,
	attribute string,
	expression hclsyntax.Expression,
) {
	var commands []hcl.Range
	_ = hclsyntax.VisitAll(
		expression,
		func(node hclsyntax.Node) hcl.Diagnostics {
			switch typed := node.(type) {
			case *hclsyntax.ObjectConsExpr:
				for _, item := range typed.Items {
					if commandField(literalString(item.KeyExpr)) {
						commands = append(commands, item.ValueExpr.Range())
					}
				}
			case *hclsyntax.FunctionCallExpr:
				switch terraformFunction(typed.Name) {
				case mergeFunction:
					scan.checkMerge(path.Dir(filename), address, typed)
				case yamlEncodeFunction, jsonEncodeFunction:
					if len(typed.Args) == 1 && literalManifest(typed.Args[0]) {
						scan.add(
							typed.Range(),
							hygienePayload,
							address+"/manifest",
							"Move this manifest into a file and load it with file() or templatefile()",
							true,
						)
					}
				}
			case *hclsyntax.TemplateExpr:
				value := templateText(typed)
				if embeddedFormat(
					commandField(attribute) || insideRanges(typed.Range(), commands),
					value,
				) {
					identity := fmt.Sprintf(
						"%s/%x",
						address,
						sha256.Sum256([]byte(strings.TrimSpace(value))),
					)
					scan.add(
						typed.Range(),
						hygienePayload,
						identity,
						"Move this embedded configuration into a file and load it with file() or templatefile()",
						true,
					)
				}

				scan.checkRelease(typed.Range(), address, value)
			}

			return nil
		},
	)
}

// Report a key only when both merge inputs visibly define it. For example,
// local.base_guest defines vmid and mac below. Declare vmid in an object
// literal so a reviewer can see which VM supplies its ID.
//
//	Before
//	guest = merge(local.base_guest, { vmid = module.vm.vmid })
//
//	After
//	guest = {
//	  vmid = module.vm.vmid
//	  mac  = local.base_guest.mac
//	}
//
// Maps with distinct keys can still use merge to share settings.
func (scan *hygieneScan) checkMerge(directory, address string, call *hclsyntax.FunctionCallExpr) {
	seen := make(map[string]hcl.Range)

	for i, input := range call.Args {
		if call.ExpandFinal && i == len(call.Args)-1 {
			break
		}

		for key, location := range scan.keys(directory, input, 0) {
			if prior, found := seen[key]; found {
				scan.add(
					locationInFile(input.Range(), location),
					hygieneMerge,
					address+"/"+key,
					fmt.Sprintf(
						"merge() replaces key %q first set at %s; declare its value explicitly",
						key,
						prior.String(),
					),
					true,
				)
			}

			seen[key] = location
		}
	}
}

func locationInFile(input, key hcl.Range) hcl.Range {
	if input.Filename == key.Filename && input.Start.Byte <= key.Start.Byte &&
		key.End.Byte <= input.End.Byte {
		return key
	}

	return input
}

func (scan *hygieneScan) keys(
	directory string,
	expression hclsyntax.Expression,
	depth int,
) map[string]hcl.Range {
	if depth >= hygieneKeyDepth {
		return nil
	}

	switch typed := expression.(type) {
	case *hclsyntax.ObjectConsExpr:
		return objectKeyRanges(typed)
	case *hclsyntax.ParenthesesExpr:
		return scan.keys(directory, typed.Expression, depth+1)
	case *hclsyntax.ScopeTraversalExpr:
		resolved := scan.selectExpression(
			scan.resolveTraversal(directory, typed.Traversal),
			depth+1,
		)

		return scan.keys(resolved.directory, resolved.value, depth+1)
	case *hclsyntax.FunctionCallExpr:
		if typed.Name != "merge" || typed.ExpandFinal {
			return nil
		}

		keys := make(map[string]hcl.Range)

		for _, argument := range typed.Args {
			maps.Copy(keys, scan.keys(directory, argument, depth+1))
		}

		return keys
	}

	return nil
}

func (scan *hygieneScan) resolveTraversal(
	directory string,
	traversal hcl.Traversal,
) resolvedExpression {
	resolved := resolvedExpression{directory: directory, value: nil, selection: nil}
	module := scan.modules[directory]
	if len(traversal) < traversalPrefixLength {
		return resolved
	}

	member, ok := traversal[1].(hcl.TraverseAttr)
	if !ok {
		return resolved
	}

	if traversal.RootName() == "local" {
		resolved.value = module.locals[member.Name]
		resolved.selection = traversal[traversalPrefixLength:]
	}

	if traversal.RootName() == moduleBlock && len(traversal) >= traversalModuleOutputLength {
		resolved.directory = module.modules[member.Name]
		if output, ok := traversal[traversalPrefixLength].(hcl.TraverseAttr); ok {
			resolved.value = scan.modules[resolved.directory].outputs[output.Name]
			resolved.selection = traversal[traversalModuleOutputLength:]
		}
	}

	return resolved
}

func (scan *hygieneScan) selectExpression(
	resolved resolvedExpression,
	depth int,
) resolvedExpression {
	if len(resolved.selection) == 0 {
		return resolved
	}

	empty := resolvedExpression{directory: resolved.directory, value: nil, selection: nil}
	if depth >= hygieneKeyDepth {
		return empty
	}

	switch typed := resolved.value.(type) {
	case *hclsyntax.ScopeTraversalExpr:
		selected := scan.resolveTraversal(resolved.directory, typed.Traversal)
		selected.selection = append(slices.Clone(selected.selection), resolved.selection...)

		return scan.selectExpression(selected, depth+1)
	case *hclsyntax.ObjectConsExpr:
		member, ok := resolved.selection[0].(hcl.TraverseAttr)
		if !ok {
			return empty
		}

		for _, item := range typed.Items {
			if literalString(item.KeyExpr) == member.Name {
				resolved.value = item.ValueExpr
				resolved.selection = resolved.selection[1:]

				return scan.selectExpression(resolved, depth+1)
			}
		}
	}

	return empty
}

func objectKeyRanges(expression *hclsyntax.ObjectConsExpr) map[string]hcl.Range {
	keys := make(map[string]hcl.Range)

	for _, item := range expression.Items {
		if key := literalString(item.KeyExpr); key != "" {
			keys[key] = item.KeyExpr.Range()
		}
	}

	return keys
}

// Two matching paths may represent independent settings. Show both locations
// and let a reviewer decide whether they should share one named value.
func (scan *hygieneScan) reportLiterals() {
	for _, literals := range scan.literal.literals {
		for key, locations := range literals {
			if len(locations) < minimumRepeatedLiterals {
				continue
			}

			slices.SortFunc(
				locations,
				func(a, b hcl.Range) int {
					return cmp.Or(
						cmp.Compare(a.Filename, b.Filename),
						cmp.Compare(a.Start.Byte, b.Start.Byte),
					)
				},
			)
			category, _, _ := strings.Cut(key, "\x00")
			identity := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))

			first := locations[0]
			for _, location := range locations[1:] {
				scan.add(
					location,
					hygieneLiteral,
					identity,
					fmt.Sprintf(
						"Repeated %s also appears at %s; share a named value if both uses represent one setting",
						category,
						first.String(),
					),
					false,
				)
			}
		}
	}
}
