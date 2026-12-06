// OKF concept parsing follows agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nitecon/amux/memory"
	"gopkg.in/yaml.v3"
)

const knowledgeMaxDocumentBytes = 4 * 1024 * 1024
const knowledgeMaxFrontmatterBytes = 256 * 1024
const knowledgeMaxLinks = 10000

// KnowledgeDocument is a parsed checkout OKF concept. Identity is its
// bundle-relative path, not a host path or parsed URI authority.
type KnowledgeDocument struct {
	ID, Kind, Title, Status string
	Description, StaleAfter *string
	Tags                    []string
	Document                memory.OKFDocument
	Links                   []KnowledgeLink
	Diagnostics             []KnowledgeDiagnostic
}

type KnowledgeLink struct {
	Label, Target, ResolvedID string
	External                  bool
	Line                      int
}
type KnowledgeDiagnostic struct{ Path, Level, Code, Message string }

// ParseKnowledgeDocument parses one authored OKF document using the pinned
// agent-tools syntax and limits. Empty string types are accepted by v2.0.0.
func ParseKnowledgeDocument(id, text string) (KnowledgeDocument, error) {
	return parseKnowledgeDocument(id, text, true)
}

func parseKnowledgeDocument(id, text string, authored bool) (KnowledgeDocument, error) {
	var result KnowledgeDocument
	if err := knowledgeValidatePath(id); err != nil {
		return result, err
	}
	if authored && len(text) > knowledgeMaxDocumentBytes {
		return result, fmt.Errorf("OKF concept exceeds byte limit: %s", id)
	}
	if !utf8.ValidString(text) {
		return result, fmt.Errorf("OKF concept is not valid UTF-8: %s", id)
	}
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		rest, ok = strings.CutPrefix(text, "---\r\n")
	}
	if !ok {
		return result, fmt.Errorf("OKF concept must begin with YAML frontmatter")
	}
	marker := "\n---\n"
	if !strings.Contains(rest, marker) {
		marker = "\r\n---\r\n"
	}
	raw, body, ok := strings.Cut(rest, marker)
	if !ok {
		return result, fmt.Errorf("OKF frontmatter is not terminated")
	}
	if len(raw) > knowledgeMaxFrontmatterBytes {
		return result, fmt.Errorf("OKF frontmatter exceeds byte limit: %s", id)
	}
	metadata, err := memory.ParseOKFFrontmatter(raw)
	if err != nil {
		return result, err
	}
	kind, exists := knowledgeString(metadata, "type")
	if !exists {
		return result, fmt.Errorf("OKF concept is missing required type: %s", id)
	}
	title, hasTitle := knowledgeString(metadata, "title")
	if !hasTitle {
		title = knowledgeFirstHeading(body)
		if title == "" {
			title = id
		}
	}
	status, exists := knowledgeString(metadata, "status")
	if !exists {
		status = "stable"
	}
	result = KnowledgeDocument{ID: id, Kind: kind, Title: title, Status: status, Document: memory.OKFDocument{RawFrontmatter: raw, Body: body, Metadata: metadata}}
	if v, ok := knowledgeString(metadata, "description"); ok {
		result.Description = &v
	}
	if v, ok := knowledgeString(metadata, "stale_after"); ok {
		result.StaleAfter = &v
	}
	if tags := knowledgeValue(metadata, "tags"); tags != nil && tags.Kind == yaml.SequenceNode {
		for _, item := range tags.Content {
			if value, ok := knowledgeScalar(item); ok {
				result.Tags = append(result.Tags, value)
			}
		}
	}
	if knowledgeValue(metadata, "timestamp") != nil {
		result.Diagnostics = append(result.Diagnostics, KnowledgeDiagnostic{id, "info", "okf-0.1-timestamp", "normalized legacy timestamp as generated.at fallback"})
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == "# Citations" {
			result.Diagnostics = append(result.Diagnostics, KnowledgeDiagnostic{id, "info", "okf-0.1-citations", "retained legacy Citations section as provenance fallback"})
			break
		}
	}
	result.Links, err = knowledgeExtractLinks(body)
	if err != nil {
		return KnowledgeDocument{}, err
	}
	return result, nil
}

func knowledgeValue(node *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Tag == "!!str" && node.Content[i].Value == key {
			v := node.Content[i+1]
			if v.Kind == yaml.AliasNode {
				return v.Alias
			}
			return v
		}
	}
	return nil
}
func knowledgeScalar(node *yaml.Node) (string, bool) {
	return memory.OKFString(node)
}
func knowledgeString(node *yaml.Node, key string) (string, bool) {
	return knowledgeScalar(knowledgeValue(node, key))
}
func knowledgeFirstHeading(body string) string {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "# "))
		}
	}
	return ""
}

func knowledgeExtractLinks(body string) ([]KnowledgeLink, error) {
	var links []KnowledgeLink
	fenced := false
	for i, line := range strings.Split(body, "\n") {
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		remaining := line
		for {
			start := strings.IndexByte(remaining, '[')
			if start < 0 {
				break
			}
			after := remaining[start+1:]
			end := strings.Index(after, "](")
			if end < 0 {
				break
			}
			targetPart := after[end+2:]
			close := strings.IndexByte(targetPart, ')')
			if close < 0 {
				break
			}
			target := strings.TrimSpace(targetPart[:close])
			if target != "" {
				if len(links) >= knowledgeMaxLinks {
					return nil, fmt.Errorf("OKF concept exceeds link limit of %d", knowledgeMaxLinks)
				}
				links = append(links, KnowledgeLink{Label: after[:end], Target: target, External: knowledgeExternal(target), Line: i + 1})
			}
			remaining = targetPart[close+1:]
		}
	}
	return links, nil
}
func knowledgeExternal(target string) bool {
	return strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "file:") || strings.Contains(target, "://")
}
func knowledgeValidatePath(id string) error {
	if id == "" || strings.ContainsAny(id, "\x00\\:") || strings.HasPrefix(id, "/") {
		return fmt.Errorf("invalid OKF relative path: %q", id)
	}
	for _, part := range strings.Split(id, "/") {
		if part == ".." {
			return fmt.Errorf("unsafe OKF relative path: %s", id)
		}
	}
	return nil
}

// ResolveKnowledgeLinks resolves links within this in-memory bundle. Broken and
// unsafe targets remain unresolved with the reference's diagnostics.
func ResolveKnowledgeLinks(documents []KnowledgeDocument) {
	known := make(map[string]bool, len(documents))
	for _, doc := range documents {
		known[doc.ID] = true
	}
	for i := range documents {
		doc := &documents[i]
		kept := doc.Diagnostics[:0]
		for _, diagnostic := range doc.Diagnostics {
			if diagnostic.Code != "broken-link" && diagnostic.Code != "unsafe-link" {
				kept = append(kept, diagnostic)
			}
		}
		doc.Diagnostics = kept
		for j := range doc.Links {
			link := &doc.Links[j]
			link.ResolvedID = ""
			if link.External {
				continue
			}
			resolved, err := knowledgeResolveLink(doc.ID, link.Target)
			if err != nil {
				doc.Diagnostics = append(doc.Diagnostics, KnowledgeDiagnostic{doc.ID, "error", "unsafe-link", err.Error()})
				continue
			}
			if known[resolved] {
				link.ResolvedID = resolved
			} else {
				doc.Diagnostics = append(doc.Diagnostics, KnowledgeDiagnostic{doc.ID, "warning", "broken-link", "link target does not exist: " + resolved})
			}
		}
	}
}
func knowledgeResolveLink(id, target string) (string, error) {
	target, _, _ = strings.Cut(target, "#")
	if target == "" {
		return id, nil
	}
	var parts []string
	joined := strings.TrimPrefix(target, "/")
	if !strings.HasPrefix(target, "/") {
		parent := path.Dir(id)
		if parent != "." {
			parts = strings.Split(parent, "/")
			joined = parent + "/" + target
		}
	}
	target = strings.TrimPrefix(target, "/")
	if strings.HasPrefix(target, "/") {
		return "", fmt.Errorf("OKF path is host-absolute: %s", target)
	}
	for _, part := range strings.Split(target, "/") {
		switch part {
		case "", ".":
			continue
		case "..":
			if len(parts) == 0 {
				return "", fmt.Errorf("OKF path escapes bundle: %s", joined)
			}
			parts = parts[:len(parts)-1]
		default:
			parts = append(parts, part)
		}
	}
	result := strings.Join(parts, "/")
	if err := knowledgeValidatePath(result); err != nil {
		return "", err
	}
	return result, nil
}
