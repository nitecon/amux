// Relationship extraction is adapted from agent-tools v2.0.0 (Apache-2.0).
// This Go translation changes the original Rust implementation.
package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

type relationship struct {
	Kind, SourceSymbol, SourceStableKey, Target, Confidence string
	StartLine, EndLine, StartByte, EndByte                  int
}

type relationshipQuery struct {
	kind, query    string
	classifyCSharp bool
}

func relationshipQueries(language string) []relationshipQuery {
	switch language {
	case "C/C++":
		return []relationshipQuery{
			{"calls", `(call_expression function: (_) @target) @site`, false},
			{"imports", `(preproc_include path: (_) @target) @site`, false},
			{"inherits", `(class_specifier name: (type_identifier) @source (base_class_clause [(type_identifier) (qualified_identifier) (template_type)] @target)) @site
   (struct_specifier name: (type_identifier) @source (base_class_clause [(type_identifier) (qualified_identifier) (template_type)] @target)) @site`, false},
		}
	case "Rust":
		return []relationshipQuery{
			{"calls", `(call_expression function: (_) @target) @site`, false},
			{"imports", `(use_declaration argument: (_) @target) @site`, false},
			{"inherits", `(trait_item name: (type_identifier) @source (trait_bounds [(type_identifier) (scoped_type_identifier) (generic_type)] @target)) @site`, false},
			{"implements", `(impl_item trait: (_) @target type: (_) @source) @site`, false},
		}
	case "Python":
		return []relationshipQuery{
			{"calls", `(call function: (_) @target) @site`, false},
			{"imports", `(import_statement name: (_) @target) @site
   (import_from_statement module_name: (_) @target) @site`, false},
			{"inherits", `(class_definition name: (identifier) @source superclasses: (argument_list (_) @target)) @site`, false},
		}
	case "TypeScript", "JavaScript":
		return []relationshipQuery{
			{"calls", `(call_expression function: (_) @target) @site
   (new_expression constructor: (_) @target) @site`, false},
			{"imports", `(import_statement source: (string) @target) @site`, false},
			{"inherits", `(class_declaration name: (type_identifier) @source (class_heritage (extends_clause value: (_) @target))) @site
   (interface_declaration name: (type_identifier) @source (extends_type_clause (_) @target)) @site`, false},
			{"implements", `(class_declaration name: (type_identifier) @source (class_heritage (implements_clause (_) @target))) @site`, false},
		}
	case "C#":
		return []relationshipQuery{
			{"calls", `(invocation_expression function: (_) @target) @site
   (object_creation_expression type: (_) @target) @site`, false},
			{"imports", `(using_directive [(identifier) (qualified_name)] @target) @site`, false},
			{"inherits", `(class_declaration name: (identifier) @source (base_list [(identifier) (generic_name) (qualified_name)] @target)) @site
   (struct_declaration name: (identifier) @source (base_list [(identifier) (generic_name) (qualified_name)] @target)) @site
   (interface_declaration name: (identifier) @source (base_list [(identifier) (generic_name) (qualified_name)] @target)) @site`, true},
		}
	case "Go":
		return []relationshipQuery{
			{"calls", `(call_expression function: (_) @target) @site`, false},
			{"imports", `(import_spec path: (interpreted_string_literal) @target) @site`, false},
		}
	}
	return nil
}

func extractRelationships(ctx context.Context, root *sitter.Node, source []byte, language symbolLanguage, symbols []SymbolRecord) ([]relationship, error) {
	var result []relationship
	tsLanguage := sitter.NewLanguage(language.grammar())
	for _, spec := range relationshipQueries(language.name) {
		query, err := sitter.NewQuery(tsLanguage, spec.query)
		if err != nil {
			return nil, fmt.Errorf("invalid %s relationship query for %s: %w", spec.kind, language.name, err)
		}
		cursor := sitter.NewQueryCursor()
		cursor.SetMatchLimit(10000)
		matches := cursor.Matches(query, root, source)
		captureNames := query.CaptureNames()
		for match := matches.Next(); match != nil; match = matches.Next() {
			if err := ctx.Err(); err != nil {
				cursor.Close()
				query.Close()
				return nil, err
			}
			var sourceNode, site *sitter.Node
			var targets []sitter.Node
			for _, capture := range match.Captures {
				node := capture.Node
				switch captureNames[capture.Index] {
				case "source":
					sourceNode = &node
				case "site":
					site = &node
				case "target":
					targets = append(targets, node)
				}
			}
			for _, targetNode := range targets {
				switch targetNode.Kind() {
				case "access_specifier", "comment", "type_arguments", "argument_list", "keyword_argument":
					continue
				}
				target := strings.TrimSpace(targetNode.Utf8Text(source))
				if spec.kind == "imports" {
					target = strings.TrimSpace(strings.Trim(target, "\"'"))
				}
				if target == "" {
					continue
				}
				actualSite := site
				if actualSite == nil {
					actualSite = &targetNode
				}
				sourceName := ""
				if sourceNode != nil {
					sourceName = strings.TrimSpace(sourceNode.Utf8Text(source))
				}
				if sourceName == "" {
					sourceName = relationshipOwner(actualSite, source, language)
				}
				kind, confidence := spec.kind, "extracted"
				if spec.classifyCSharp {
					kind, confidence = classifyCSharpTarget(target)
				}
				result = append(result, relationship{Kind: kind, SourceSymbol: sourceName, Target: target, Confidence: confidence, StartLine: int(actualSite.StartPosition().Row) + 1, EndLine: int(actualSite.EndPosition().Row) + 1, StartByte: int(actualSite.StartByte()), EndByte: int(actualSite.EndByte())})
			}
		}
		exceeded := cursor.DidExceedMatchLimit()
		cursor.Close()
		query.Close()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if exceeded {
			return nil, fmt.Errorf("%s relationship query exceeded the match limit for %s", spec.kind, language.name)
		}
	}
	kindOrder := map[string]int{"calls": 0, "imports": 1, "inherits": 2, "implements": 3}
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		if a.StartByte != b.StartByte {
			return a.StartByte < b.StartByte
		}
		if a.EndByte != b.EndByte {
			return a.EndByte < b.EndByte
		}
		if a.Kind != b.Kind {
			return kindOrder[a.Kind] < kindOrder[b.Kind]
		}
		if a.SourceSymbol != b.SourceSymbol {
			return a.SourceSymbol < b.SourceSymbol
		}
		return a.Target < b.Target
	})
	unique := result[:0]
	for _, item := range result {
		if len(unique) == 0 || unique[len(unique)-1] != item {
			unique = append(unique, item)
		}
	}
	keys := stableSymbolKeys(symbols)
	for i := range unique {
		unique[i].SourceStableKey = relationshipSourceKey(unique[i], symbols, keys)
	}
	return unique, nil
}

func relationshipOwner(node *sitter.Node, source []byte, language symbolLanguage) string {
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		if _, ok := language.kinds[parent.Kind()]; ok {
			if name, ok := symbolName(parent, source, language); ok {
				return name
			}
		}
	}
	return ""
}

func classifyCSharpTarget(target string) (string, string) {
	simple := target
	if i := strings.LastIndex(simple, "."); i >= 0 {
		simple = simple[i+1:]
	}
	if i := strings.IndexByte(simple, '<'); i >= 0 {
		simple = simple[:i]
	}
	if strings.HasPrefix(simple, "I") {
		r, _ := utf8.DecodeRuneInString(simple[1:])
		if unicode.IsUpper(r) {
			return "implements", "ambiguous"
		}
	}
	return "inherits", "ambiguous"
}

func stableSymbolKeys(symbols []SymbolRecord) []string {
	occurrences := make(map[string]int)
	keys := make([]string, len(symbols))
	for i, symbol := range symbols {
		base := symbol.Name + ":" + symbol.Kind
		if symbol.Parent != "" {
			base = symbol.Parent + "::" + base
		}
		n := occurrences[base]
		occurrences[base]++
		keys[i] = base
		if n > 0 {
			keys[i] = fmt.Sprintf("%s~%d", base, n)
		}
	}
	return keys
}

func relationshipSourceKey(rel relationship, symbols []SymbolRecord, keys []string) string {
	best, width := -1, int(^uint(0)>>1)
	for i, symbol := range symbols {
		if symbol.Name == rel.SourceSymbol && symbol.StartLine <= rel.StartLine && symbol.EndLine >= rel.EndLine && symbol.EndLine-symbol.StartLine < width {
			best = i
			width = symbol.EndLine - symbol.StartLine
		}
	}
	if best < 0 {
		return ""
	}
	return keys[best]
}
