// Symbol extraction is adapted from agent-tools v2.0.0 (Apache-2.0).
// This Go translation changes the original Rust implementation.
package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
	"unsafe"

	sitter "github.com/tree-sitter/go-tree-sitter"
	csharp "github.com/tree-sitter/tree-sitter-c-sharp/bindings/go"
	cpp "github.com/tree-sitter/tree-sitter-cpp/bindings/go"
	golang "github.com/tree-sitter/tree-sitter-go/bindings/go"
	python "github.com/tree-sitter/tree-sitter-python/bindings/go"
	rust "github.com/tree-sitter/tree-sitter-rust/bindings/go"
	typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

// SymbolRecord identifies one syntactic symbol in a particular source file.
// Lines are one-based and bytes form a zero-based half-open range.
type SymbolRecord struct {
	Name, Kind, File, Language, Parent string
	StartLine, EndLine                 int
	StartByte, EndByte                 int
}

type symbolLanguage struct {
	name    string
	grammar func() unsafe.Pointer
	kinds   map[string]string
	names   map[string]bool
}

func symbolLanguages(file string) (symbolLanguage, error) {
	ext := strings.TrimPrefix(filepath.Ext(file), ".")
	var lang symbolLanguage
	switch ext {
	case "cpp", "cc", "cxx", "c", "h", "hpp", "hxx", "hh":
		lang = symbolLanguage{"C/C++", cpp.Language, map[string]string{"function_definition": "fn", "declaration": "var", "class_specifier": "class", "struct_specifier": "struct", "enum_specifier": "enum", "namespace_definition": "namespace", "template_declaration": "fn", "preproc_def": "macro", "preproc_function_def": "macro", "type_definition": "type"}, names("identifier", "field_identifier", "type_identifier", "namespace_identifier")}
	case "rs":
		lang = symbolLanguage{"Rust", rust.Language, map[string]string{"function_item": "fn", "struct_item": "struct", "enum_item": "enum", "trait_item": "trait", "impl_item": "impl", "mod_item": "mod", "type_item": "type", "macro_definition": "macro", "const_item": "const", "static_item": "var"}, names("identifier", "type_identifier")}
	case "py", "pyi":
		lang = symbolLanguage{"Python", python.Language, map[string]string{"function_definition": "fn", "class_definition": "class", "decorated_definition": "fn"}, names("identifier")}
	case "ts", "tsx", "js", "jsx", "mjs", "cjs":
		name := "TypeScript"
		if ext == "js" || ext == "jsx" || ext == "mjs" || ext == "cjs" {
			name = "JavaScript"
		}
		lang = symbolLanguage{name, typescript.LanguageTypescript, map[string]string{"function_declaration": "fn", "class_declaration": "class", "method_definition": "method", "lexical_declaration": "var", "export_statement": "var", "interface_declaration": "interface", "type_alias_declaration": "type", "enum_declaration": "enum"}, names("identifier", "property_identifier", "type_identifier")}
	case "cs":
		lang = symbolLanguage{"C#", csharp.Language, map[string]string{"method_declaration": "method", "class_declaration": "class", "struct_declaration": "struct", "enum_declaration": "enum", "interface_declaration": "interface", "namespace_declaration": "namespace", "property_declaration": "prop"}, names("identifier")}
	case "go":
		lang = symbolLanguage{"Go", golang.Language, map[string]string{"function_declaration": "fn", "method_declaration": "method", "type_spec": "type", "type_alias": "type", "const_declaration": "const", "var_declaration": "var"}, names("identifier", "type_identifier", "field_identifier")}
	default:
		return lang, fmt.Errorf("Error: Unsupported language: No grammar for extension: .%s\n", ext)
	}
	return lang, nil
}

func names(items ...string) map[string]bool {
	result := make(map[string]bool, len(items))
	for _, item := range items {
		result[item] = true
	}
	return result
}

// ExtractSymbols parses the current file and returns its symbols in source order.
func ExtractSymbols(ctx context.Context, directory, file string) ([]SymbolRecord, error) {
	_, records, err := parseSymbols(ctx, directory, file)
	return records, err
}

// Symbols renders the symbols in a file in the reference command's format.
// A non-empty kind keeps only symbols of that displayed kind, such as fn.
func Symbols(ctx context.Context, directory, file, kind string) (string, error) {
	records, err := ExtractSymbols(ctx, directory, file)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, s := range records {
		if kind != "" && s.Kind != kind {
			continue
		}
		parent := ""
		if s.Parent != "" {
			parent = " (in " + s.Parent + ")"
		}
		fmt.Fprintf(&out, "%-10s %-30s %s:%d-%d%s\n", s.Kind, s.Name, s.File, s.StartLine, s.EndLine, parent)
	}
	return out.String(), nil
}

// Symbol renders the first exact name match and its numbered source lines.
// A non-empty kind keeps only symbols of that displayed kind.
func Symbol(ctx context.Context, directory, name, file, kind string) (string, error) {
	source, records, err := parseSymbols(ctx, directory, file)
	if err != nil {
		return "", err
	}
	for _, s := range records {
		if s.Name != name || kind != "" && s.Kind != kind {
			continue
		}
		return renderSymbol(source, s), nil
	}
	return "", fmt.Errorf("Symbol '%s' not found in %s\n", name, file)
}

func renderSymbol(source string, symbol SymbolRecord) string {
	var out strings.Builder
	fmt.Fprintf(&out, "// %s %s (%s:%d-%d)\n", symbol.Kind, symbol.Name, symbol.File, symbol.StartLine, symbol.EndLine)
	lines := markdownLines(source)
	end := min(symbol.EndLine, len(lines))
	for i := symbol.StartLine - 1; i < end; i++ {
		fmt.Fprintf(&out, "%5d | %s\n", i+1, lines[i])
	}
	out.WriteByte('\n')
	return out.String()
}

func parseSymbols(ctx context.Context, directory, file string) (string, []SymbolRecord, error) {
	parsed, err := parseSyntax(ctx, directory, file, false)
	if err != nil {
		return "", nil, err
	}
	return parsed.source, parsed.symbols, nil
}

type parsedSyntax struct {
	source        string
	symbols       []SymbolRecord
	relationships []relationship
}

// parseSyntax shares one syntax tree between symbol and relationship extraction.
func parseSyntax(ctx context.Context, directory, file string, withRelationships bool) (*parsedSyntax, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := checkoutPath(directory, file)
	if err != nil {
		return nil, err
	}
	source, err := os.ReadFile(path)
	if err != nil {
		return nil, symbolReadError(file, err)
	}
	if !utf8.Valid(source) {
		return nil, fmt.Errorf("Error: Failed to read %s\n\nCaused by:\n    stream did not contain valid UTF-8\n", file)
	}
	language, err := symbolLanguages(file)
	if err != nil {
		return nil, err
	}
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(language.grammar())); err != nil {
		return nil, err
	}
	// ParseCtx in go-tree-sitter v0.24.0 writes through a nil cancellation
	// flag. Bounded input callbacks let cancellation stop further parsing.
	tree := parser.ParseWith(func(offset int, _ sitter.Point) []byte {
		if ctx.Err() != nil || offset >= len(source) {
			return nil
		}
		return source[offset:min(offset+4096, len(source))]
	}, nil)
	if tree == nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("failed to parse source code")
	}
	defer tree.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var records []SymbolRecord
	if err := collectSymbols(ctx, tree.RootNode(), source, language, file, "", &records); err != nil {
		return nil, err
	}
	parsed := &parsedSyntax{source: string(source), symbols: records}
	if withRelationships {
		parsed.relationships, err = extractRelationships(ctx, tree.RootNode(), source, language, records)
		if err != nil {
			return nil, err
		}
	}
	return parsed, nil
}

func symbolReadError(file string, err error) error {
	if errno, ok := readErrorNumber(err); ok {
		message := errno.Error()
		if message != "" {
			message = strings.ToUpper(message[:1]) + message[1:]
		}
		return fmt.Errorf("Error: Failed to read %s\n\nCaused by:\n    %s (os error %d)\n", file, message, errno)
	}
	return fmt.Errorf("Error: Failed to read %s\n\nCaused by:\n    %v\n", file, err)
}

func collectSymbols(ctx context.Context, node *sitter.Node, source []byte, lang symbolLanguage, file, parent string, result *[]SymbolRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if kind, ok := lang.kinds[node.Kind()]; ok {
		if name, ok := symbolName(node, source, lang); ok {
			if parent != "" && (node.Kind() == "function_definition" && (lang.name == "C/C++" || lang.name == "Python") || node.Kind() == "function_item" && lang.name == "Rust") {
				kind = "method"
			}
			span := node
			if node.Kind() == "type_spec" || node.Kind() == "type_alias" {
				// Go names the type on the spec. A lone spec spans its whole
				// declaration so the extracted source starts at the keyword.
				if declared := node.ChildByFieldName("type"); declared != nil && node.Kind() == "type_spec" {
					switch declared.Kind() {
					case "struct_type":
						kind = "struct"
					case "interface_type":
						kind = "interface"
					}
				}
				if declaration := node.Parent(); declaration != nil && declaration.NamedChildCount() == 1 {
					span = declaration
				}
			}
			*result = append(*result, SymbolRecord{Name: name, Kind: kind, File: file, Language: lang.name, Parent: parent, StartLine: int(span.StartPosition().Row) + 1, EndLine: int(span.EndPosition().Row) + 1, StartByte: int(span.StartByte()), EndByte: int(span.EndByte())})
			parent = name
		}
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		if err := collectSymbols(ctx, node.Child(i), source, lang, file, parent, result); err != nil {
			return err
		}
	}
	return nil
}

func symbolName(node *sitter.Node, source []byte, lang symbolLanguage) (string, bool) {
	text := func(n *sitter.Node) string { return string(source[n.StartByte():n.EndByte()]) }
	if name := node.ChildByFieldName("name"); name != nil {
		return text(name), true
	}
	if node.Kind() == "decorated_definition" {
		if definition := node.ChildByFieldName("definition"); definition != nil {
			if name := definition.ChildByFieldName("name"); name != nil {
				return text(name), true
			}
		}
	}
	if node.Kind() == "template_declaration" {
		for i := uint(0); i < node.ChildCount(); i++ {
			if name, ok := symbolName(node.Child(i), source, lang); ok {
				return name, true
			}
		}
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		child := node.Child(i)
		if lang.names[child.Kind()] {
			return text(child), true
		}
		if strings.Contains(child.Kind(), "declarator") {
			if name, ok := declaratorName(child, source, lang); ok {
				return name, true
			}
		}
	}
	return "", false
}

func declaratorName(node *sitter.Node, source []byte, lang symbolLanguage) (string, bool) {
	if n := node.ChildByFieldName("declarator"); n != nil {
		return declaratorName(n, source, lang)
	}
	if lang.names[node.Kind()] {
		return string(source[node.StartByte():node.EndByte()]), true
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		child := node.Child(i)
		if lang.names[child.Kind()] {
			return string(source[child.StartByte():child.EndByte()]), true
		}
		if strings.Contains(child.Kind(), "declarator") {
			if name, ok := declaratorName(child, source, lang); ok {
				return name, true
			}
		}
	}
	return "", false
}
