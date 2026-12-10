// Synthesized code concepts follow agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nitecon/amux/storage"
	"gopkg.in/yaml.v3"
	"lukechampine.com/blake3"
)

type syntheticEdge struct{ relation, target, confidence string }

// SynthesizeCodeKnowledge constructs virtual CodeModule and CodeSymbol
// documents from one checkout snapshot file and its exact source bytes. The
// source is checked against the snapshot before any byte spans are used. The
// caller owns checkout selection and snapshot freshness; this function does no
// I/O, indexing, persistence, or resource resolution outside this one file.
func SynthesizeCodeKnowledge(ctx context.Context, file storage.CodeIndexFile, source string) ([]KnowledgeDocument, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !utf8.ValidString(source) {
		return nil, fmt.Errorf("source is not valid UTF-8")
	}
	if err := knowledgeValidatePath(file.Path); err != nil {
		return nil, err
	}
	actual := sha256.Sum256([]byte(source))
	if hex.EncodeToString(actual[:]) != file.ContentHash {
		return nil, fmt.Errorf("source does not match indexed content hash")
	}
	var symbols []SymbolRecord
	if err := json.Unmarshal(file.Symbols, &symbols); err != nil {
		return nil, fmt.Errorf("decode symbols: %w", err)
	}
	var relationships []relationship
	if err := json.Unmarshal(file.Relationships, &relationships); err != nil {
		return nil, fmt.Errorf("decode relationships: %w", err)
	}
	if !isProjectKnowledge(file.Path) {
		return []KnowledgeDocument{}, nil
	}
	switch file.Language {
	case "C/C++", "Rust", "Python", "TypeScript", "JavaScript", "C#", "Go":
	default:
		return nil, fmt.Errorf("unsupported synthesis language %q", file.Language)
	}
	for _, s := range symbols {
		if s.File != file.Path || s.Language != file.Language || s.StartLine < 1 || s.EndLine < s.StartLine || s.StartByte < 0 || s.EndByte < s.StartByte || s.EndByte > len(source) || s.StartByte < len(source) && !utf8.RuneStart(source[s.StartByte]) || s.EndByte < len(source) && !utf8.RuneStart(source[s.EndByte]) {
			return nil, fmt.Errorf("invalid indexed symbol span for %s", s.Name)
		}
	}
	keys := stableSymbolKeys(symbols)
	exported := make([]bool, len(symbols))
	count := 0
	for i, s := range symbols {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		exported[i] = s.Kind != "impl" && s.Kind != "var" && s.Kind != "prop" && !synthTestSymbol(keys[i]) && synthExported(s, file.Language, source)
		if exported[i] {
			count++
		}
	}
	digest := blake3.Sum256([]byte(source))
	contentHash := hex.EncodeToString(digest[:])
	moduleID := "code/" + file.Path + ".md"
	var body strings.Builder
	fmt.Fprintf(&body, "# %s\n\n", file.Path)
	if header := synthHeader(source); header != "" {
		fmt.Fprintf(&body, "%s\n\n", header)
	}
	fmt.Fprintf(&body, "`%s` — %s, %d symbols, %d exported.\n", file.Path, file.Language, len(symbols), count)
	if count > 0 {
		body.WriteString("\n## Exported symbols\n\n")
		for i, s := range symbols {
			if exported[i] {
				fmt.Fprintf(&body, "- [%s](/%s) — %s, lines %d-%d\n", s.Name, synthSymbolID(file.Path, keys[i]), s.Kind, s.StartLine, s.EndLine)
			}
		}
	}
	if len(symbols) > count {
		body.WriteString("\n## Internal symbols\n\n")
		for i, s := range symbols {
			if !exported[i] {
				fmt.Fprintf(&body, "- `%s` — %s, lines %d-%d\n", s.Name, s.Kind, s.StartLine, s.EndLine)
			}
		}
	}
	var moduleEdges []syntheticEdge
	for i := range symbols {
		if exported[i] {
			moduleEdges = append(moduleEdges, syntheticEdge{"contains", "/" + synthSymbolID(file.Path, keys[i]), "resolved"})
		}
	}
	var fileEdges []syntheticEdge
	for _, r := range relationships {
		if r.SourceSymbol == "" {
			fileEdges = append(fileEdges, syntheticEdge{r.Kind, r.Target, r.Confidence})
		}
	}
	sort.SliceStable(fileEdges, func(i, j int) bool {
		if fileEdges[i].relation != fileEdges[j].relation {
			return fileEdges[i].relation < fileEdges[j].relation
		}
		return fileEdges[i].target < fileEdges[j].target
	})
	for i, e := range fileEdges {
		if i == 0 || e.relation != fileEdges[i-1].relation || e.target != fileEdges[i-1].target {
			moduleEdges = append(moduleEdges, e)
		}
	}
	common := []synthField{{"extractor", "okf-synth/1"}, {"language", file.Language}, {"path", file.Path}, {"content_hash", contentHash}}
	moduleExt := append(append([]synthField{}, common...), synthField{"symbol_count", len(symbols)}, synthField{"exported_count", count})
	module, err := synthDocument(moduleID, "CodeModule", file.Path, []string{strings.ToLower(file.Language)}, moduleExt, moduleEdges, body.String())
	if err != nil {
		return nil, err
	}
	result := []KnowledgeDocument{module}
	for i, s := range symbols {
		if !exported[i] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body.Reset()
		fmt.Fprintf(&body, "# %s\n\n%s defined in [%s](/%s) at lines %d-%d (%s).\n", s.Name, s.Kind, file.Path, moduleID, s.StartLine, s.EndLine, file.Language)
		if doc := synthDocComment(source, s.StartByte); doc != "" {
			fmt.Fprintf(&body, "\n%s\n", doc)
		}
		if sig := synthSignature(source, s); sig != "" {
			fmt.Fprintf(&body, "\n```%s\n%s\n```\n", strings.ToLower(file.Language), sig)
		}
		var outgoing []relationship
		for _, r := range relationships {
			if r.SourceSymbol == s.Name && r.StartLine >= s.StartLine && r.EndLine <= s.EndLine {
				outgoing = append(outgoing, r)
			}
		}
		if len(outgoing) > 0 {
			body.WriteString("\n## Relationships\n\n")
			for _, r := range outgoing {
				fmt.Fprintf(&body, "- %s `%s` (line %d)\n", r.Kind, r.Target, r.StartLine)
			}
		}
		edges := []syntheticEdge{{"defined_in", "/" + moduleID, "resolved"}}
		for _, r := range outgoing {
			edges = append(edges, syntheticEdge{r.Kind, r.Target, r.Confidence})
		}
		ext := append(append([]synthField{}, common...), synthField{"symbol_kind", s.Kind}, synthField{"stable_key", keys[i]}, synthField{"start_line", s.StartLine}, synthField{"end_line", s.EndLine})
		doc, err := synthDocument(synthSymbolID(file.Path, keys[i]), "CodeSymbol", s.Name, []string{strings.ToLower(file.Language), s.Kind}, ext, edges, body.String())
		if err != nil {
			return nil, err
		}
		result = append(result, doc)
	}
	ResolveKnowledgeLinks(result)
	return result, nil
}

type synthField struct {
	key   string
	value any
}

func synthDocument(id, kind, title string, tags []string, extension []synthField, edges []syntheticEdge, body string) (KnowledgeDocument, error) {
	var out strings.Builder
	out.WriteString("---\nokf_version: '0.2'\nstatus: stable\ntags:\n")
	for _, tag := range tags {
		fmt.Fprintf(&out, "- %s\n", synthYAMLString(tag, 2))
	}
	fmt.Fprintf(&out, "title: %s\ntype: %s\nx-agent-tools:\n", synthYAMLString(title, 2), synthYAMLString(kind, 2))
	for _, f := range extension {
		switch v := f.value.(type) {
		case string:
			fmt.Fprintf(&out, "  %s: %s\n", f.key, synthYAMLString(v, 4))
		case int:
			fmt.Fprintf(&out, "  %s: %d\n", f.key, v)
		}
	}
	if len(edges) > 0 {
		out.WriteString("  relationships:\n")
		for _, e := range edges {
			fmt.Fprintf(&out, "  - relation: %s\n    target: %s\n    confidence: %s\n", synthYAMLString(e.relation, 6), synthYAMLString(e.target, 6), synthYAMLString(e.confidence, 6))
		}
	}
	out.WriteString("---\n")
	out.WriteString(body)
	return parseKnowledgeDocument(id, out.String(), false)
}
func synthYAMLString(value string, indent int) string {
	// yaml.v3 quotes YAML 1.1 booleans; serde_yaml uses YAML 1.2 and emits
	// these ordinary words without quotes.
	switch strings.ToLower(value) {
	case "y", "n", "yes", "no", "on", "off":
		return value
	}
	encoded, err := yaml.Marshal(value)
	if err != nil {
		return "''"
	}
	s := strings.TrimSuffix(string(encoded), "\n")
	if strings.HasPrefix(s, "|") || strings.HasPrefix(s, ">") {
		lines := strings.Split(s, "\n")
		for i := 1; i < len(lines); i++ {
			lines[i] = strings.Repeat(" ", indent) + strings.TrimPrefix(lines[i], "    ")
		}
		return strings.Join(lines, "\n")
	}
	if strings.HasPrefix(s, "\"") && strings.HasSuffix(s, "\"") && !strings.ContainsAny(value, "\r\n\t") {
		return "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return s
}
func synthSymbolID(file, key string) string {
	var slug strings.Builder
	for _, r := range key {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			slug.WriteRune(r)
		} else {
			slug.WriteByte('-')
		}
	}
	sum := blake3.Sum256([]byte(key))
	return "code/" + file + "/" + strings.Trim(slug.String(), "-") + "-" + hex.EncodeToString(sum[:4]) + ".md"
}
func isProjectKnowledge(file string) bool {
	for _, part := range strings.Split(strings.ReplaceAll(file, `\`, "/"), "/") {
		switch part {
		case "tests", "test", "testdata", "fixtures", "__tests__", "__fixtures__", "__mocks__", "node_modules":
			return false
		}
	}
	name := path.Base(file)
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	return !strings.HasSuffix(stem, "_test") && !strings.HasSuffix(stem, ".test") && !strings.HasSuffix(stem, ".spec") && !strings.HasSuffix(stem, "_spec") && !strings.HasPrefix(stem, "test_") && stem != "conftest"
}
func synthTestSymbol(key string) bool {
	return strings.HasPrefix(key, "tests::") || strings.HasPrefix(key, "test::") || strings.Contains(key, "::tests::")
}
func synthExported(s SymbolRecord, language, source string) bool {
	declaration := synthDeclaration(source, s.StartByte)
	switch language {
	case "Rust":
		return strings.HasPrefix(declaration, "pub ") || strings.HasPrefix(declaration, "pub(")
	case "Go":
		r, _ := utf8.DecodeRuneInString(s.Name)
		return unicode.IsUpper(r) || unicode.Is(unicode.Other_Uppercase, r)
	case "Python":
		return !strings.HasPrefix(s.Name, "_") && s.Parent == ""
	case "TypeScript", "JavaScript":
		return strings.HasPrefix(declaration, "export") || strings.Contains(declaration, " export ")
	case "C#":
		return strings.Contains(declaration, "public")
	case "C/C++":
		return s.Parent == ""
	}
	return false
}
func synthDeclaration(source string, start int) string {
	for _, line := range strings.Split(source[start:], "\n") {
		trim := strings.TrimLeftFunc(line, unicode.IsSpace)
		if trim != "" && !strings.HasPrefix(trim, "#") && !strings.HasPrefix(trim, "//") {
			return trim
		}
	}
	return ""
}
func synthDocComment(source string, start int) string {
	lines := strings.Split(strings.TrimSuffix(source[:start], "\n"), "\n")
	var found []string
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" && len(found) == 0 {
			continue
		}
		matched := false
		for _, prefix := range []string{"///", "//!", "//", "#", "*"} {
			if strings.HasPrefix(line, prefix) {
				found = append(found, strings.TrimSpace(strings.TrimPrefix(line, prefix)))
				matched = true
				break
			}
		}
		if !matched {
			break
		}
	}
	for i, j := 0, len(found)-1; i < j; i, j = i+1, j-1 {
		found[i], found[j] = found[j], found[i]
	}
	text := strings.Join(found, "\n")
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text
}
func synthSignature(source string, s SymbolRecord) string {
	lines := strings.Split(source[s.StartByte:s.EndByte], "\n")
	var result []string
	for _, line := range lines {
		if len(result) >= 5 {
			break
		}
		line = strings.TrimRightFunc(line, unicode.IsSpace)
		result = append(result, line)
		if strings.HasSuffix(line, "{") || strings.HasSuffix(line, ":") || strings.HasSuffix(line, ";") {
			break
		}
	}
	text := strings.Join(result, "\n")
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text
}
func synthHeader(source string) string {
	var lines []string
	for _, line := range strings.Split(source, "\n") {
		line = strings.TrimSpace(line)
		if line == "" && len(lines) == 0 {
			continue
		}
		if strings.HasPrefix(line, "//!") {
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(line, "//!")))
		} else if strings.HasPrefix(line, "///") {
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(line, "///")))
		} else {
			break
		}
	}
	return strings.Join(lines, "\n")
}
