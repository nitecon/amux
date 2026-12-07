package memory

import (
	"bytes"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"gopkg.in/yaml.v3"
)

// OKFRenderContext supplies identity fields injected by the pinned
// agent-memory v1.13.11 normalized renderer
// (memory/src/okf/handlers.rs:normalize_candidate). Revision is the semantic
// OKF revision, not the gateway's server revision.
type OKFRenderContext struct {
	ID           string
	Revision     int64
	MemoryType   string
	Scope        string
	ProjectIdent string
}

// RenderNormalizedOKFDocument parses and normalizes one OKF document using
// the pinned agent-memory renderer's field order and identity metadata rules.
// It renders relationships supplied in the document; loading persisted
// relationships and constructing a gateway revision envelope belong to the
// caller's record workflow.
func RenderNormalizedOKFDocument(document string, context OKFRenderContext) (string, error) {
	return renderNormalizedOKFDocument(document, context, true)
}

func renderNormalizedOKFDocument(document string, context OKFRenderContext, includeRevision bool) (string, error) {
	if err := validateOKFRenderContextForRevision(context, includeRevision); err != nil {
		return "", err
	}
	concept, err := semanticParseConcept(document)
	if err != nil {
		return "", err
	}
	fields := concept.fields
	metadata, _ := fields["x-agent-memory"].(map[string]any)
	if metadata == nil {
		metadata = make(map[string]any)
	}
	metadata["id"] = context.ID
	if includeRevision {
		metadata["revision"] = uint64(context.Revision)
	} else {
		delete(metadata, "revision")
	}
	metadata["memory_type"] = context.MemoryType
	metadata["scope"] = context.Scope
	switch context.Scope {
	case "project":
		metadata["project"] = context.ProjectIdent
	case "global":
		metadata["project"] = "__global__"
	case "unscoped":
		delete(metadata, "project")
	}
	fields["x-agent-memory"] = metadata

	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, key := range []string{"type", "title", "description", "resource", "tags", "sources", "usage_window", "generated", "verified", "status", "stale_after", "runtime", "parameters", "computation", "executor", "attester", "x-agent-memory"} {
		value := fields[key]
		if value == nil {
			continue
		}
		if list, ok := value.([]any); ok && len(list) == 0 {
			continue
		}
		if err := appendYAMLPair(root, key, value, sourceMappingValue(concept.source.Metadata, key)); err != nil {
			return "", err
		}
	}
	extensions, _ := fields["extensions"].(map[string]any)
	extensionKeys := make([]string, 0, len(extensions))
	for key := range extensions {
		extensionKeys = append(extensionKeys, key)
	}
	sort.Strings(extensionKeys)
	for _, key := range extensionKeys {
		if err := appendYAMLPair(root, key, extensions[key], sourceMappingValue(concept.source.Metadata, key)); err != nil {
			return "", err
		}
	}
	var encoded bytes.Buffer
	encoder := yaml.NewEncoder(&encoded)
	encoder.SetIndent(2)
	if err := encoder.Encode(root); err != nil {
		return "", fmt.Errorf("serialize normalized OKF: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return "", fmt.Errorf("serialize normalized OKF: %w", err)
	}
	normalized, err := NormalizeOKFYAMLIndent(encoded.String())
	if err != nil {
		return "", fmt.Errorf("normalize YAML indentation: %w", err)
	}
	return "---\n" + normalized + "---\n" + concept.source.Body, nil
}

// NormalizeOKFYAMLIndent matches serde_yaml_ng's indentationless sequences.
// yaml.v3 indents their subtrees by one level; remove that emitter indentation.
func NormalizeOKFYAMLIndent(yamlText string) (string, error) {
	var parsed yaml.Node
	if err := yaml.Unmarshal([]byte(yamlText), &parsed); err != nil {
		return "", err
	}
	sequenceStarts := make(map[int]bool)
	var collect func(*yaml.Node)
	collect = func(node *yaml.Node) {
		if node.Kind == yaml.SequenceNode && len(node.Content) > 0 {
			sequenceStarts[node.Content[0].Line] = true
		}
		for _, child := range node.Content {
			collect(child)
		}
	}
	collect(&parsed)
	lines := strings.SplitAfter(yamlText, "\n")
	shift := make([]int, len(lines))
	for lineNumber := range sequenceStarts {
		if lineNumber < 1 || lineNumber > len(lines) {
			continue
		}
		start := lineNumber - 1
		line := strings.TrimSuffix(lines[start], "\n")
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent < 2 || !strings.HasPrefix(line[indent:], "- ") {
			continue
		}
		for i := start; i < len(lines); i++ {
			content := strings.TrimSuffix(strings.TrimSuffix(lines[i], "\n"), "\r")
			if strings.TrimSpace(content) == "" {
				if len(content) >= 2 {
					shift[i] += 2
				}
				continue
			}
			currentIndent := len(content) - len(strings.TrimLeft(content, " "))
			if i > start && (currentIndent < indent || (currentIndent == indent && !strings.HasPrefix(content[currentIndent:], "- "))) {
				break
			}
			shift[i] += 2
		}
	}
	for i, line := range lines {
		if shift[i] > 0 {
			if shift[i] > len(line)-len(strings.TrimLeft(line, " ")) {
				return "", fmt.Errorf("invalid YAML sequence indentation at line %d", i+1)
			}
			lines[i] = line[shift[i]:]
		}
	}
	return strings.Join(lines, ""), nil
}

func validateOKFRenderContext(context OKFRenderContext) error {
	return validateOKFRenderContextForRevision(context, true)
}

func validateOKFRenderContextForRevision(context OKFRenderContext, includeRevision bool) error {
	parsed, err := uuid.Parse(context.ID)
	if err != nil || parsed.String() != context.ID {
		return fmt.Errorf("OKF render ID must be a canonical UUID")
	}
	if includeRevision && context.Revision <= 0 {
		return fmt.Errorf("OKF render revision must be positive")
	}
	if strings.TrimSpace(context.MemoryType) == "" || context.MemoryType != strings.TrimSpace(context.MemoryType) {
		return fmt.Errorf("OKF render memory type must be non-empty and trimmed")
	}
	switch context.Scope {
	case "project":
		projectIdent := projectid.NormalizeIdent(context.ProjectIdent)
		if context.ProjectIdent == "" || projectIdent != context.ProjectIdent || projectIdent == "__global__" {
			return fmt.Errorf("project OKF render requires a normalized project identifier")
		}
	case "global", "unscoped":
		if context.ProjectIdent != "" {
			return fmt.Errorf("%s OKF render must not specify a project identifier", context.Scope)
		}
	default:
		return fmt.Errorf("unsupported OKF render scope %q", context.Scope)
	}
	return nil
}

func appendYAMLPair(mapping *yaml.Node, key string, value any, source *yaml.Node) error {
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	valueNode, err := normalizedYAMLNode(value, normalizedNestedOrder(key), source)
	if err != nil {
		return fmt.Errorf("serialize normalized OKF field %q: %w", key, err)
	}
	mapping.Content = append(mapping.Content, keyNode, valueNode)
	return nil
}

func normalizedNestedOrder(key string) []string {
	switch key {
	case "usage_window":
		return []string{"from", "to"}
	case "generated", "verified":
		return []string{"by", "at"}
	case "sources":
		return []string{"id", "resource", "title", "author", "usage_count", "usage_window", "last_modified"}
	case "parameters":
		return []string{"name", "type", "required"}
	case "executor", "attester":
		return []string{"resource", "receipt"}
	case "x-agent-memory":
		return []string{"id", "revision", "memory_type", "project", "scope", "edges"}
	case "edges":
		return []string{"target", "relation", "confidence"}
	default:
		return nil
	}
}

func normalizedYAMLNode(value any, preferred []string, source *yaml.Node) (*yaml.Node, error) {
	switch typed := value.(type) {
	case map[string]any:
		source = resolveYAMLAlias(source)
		node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		keys := make([]string, 0, len(typed))
		seen := make(map[string]bool, len(typed))
		preferredKeys := make(map[string]bool, len(preferred))
		for _, key := range preferred {
			preferredKeys[key] = true
			if _, ok := typed[key]; ok {
				keys = append(keys, key)
				seen[key] = true
			}
		}
		if source != nil && source.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(source.Content); i += 2 {
				if key, ok := OKFString(source.Content[i]); ok {
					if _, exists := typed[key]; exists && !seen[key] {
						keys = append(keys, key)
						seen[key] = true
					}
				}
			}
		}
		rest := make([]string, 0, len(typed)-len(keys))
		for key := range typed {
			if !seen[key] {
				rest = append(rest, key)
			}
		}
		sort.Strings(rest)
		keys = append(keys, rest...)
		for _, key := range keys {
			childOrder := []string(nil)
			if preferredKeys[key] {
				childOrder = normalizedNestedOrder(key)
			}
			child, err := normalizedYAMLNode(typed[key], childOrder, sourceMappingValue(source, key))
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, child)
		}
		return node, nil
	case []any:
		source = resolveYAMLAlias(source)
		node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for i, item := range typed {
			var sourceItem *yaml.Node
			if source != nil {
				if source.Kind == yaml.SequenceNode && i < len(source.Content) {
					sourceItem = source.Content[i]
				} else if source.Kind != yaml.SequenceNode {
					sourceItem = source
				}
			}
			child, err := normalizedYAMLNode(item, preferred, sourceItem)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, child)
		}
		return node, nil
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	case string:
		return NormalizeOKFYAMLStringNode(typed, source), nil
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprint(typed)}, nil
	case int64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprint(typed)}, nil
	case uint64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprint(typed)}, nil
	case float64:
		return normalizedYAMLFloatNode(typed), nil
	default:
		return nil, fmt.Errorf("unsupported normalized YAML value %T", value)
	}
}

func normalizedYAMLFloatNode(value float64) *yaml.Node {
	text := ""
	switch {
	case math.IsNaN(value):
		text = ".nan"
	case math.IsInf(value, 1):
		text = ".inf"
	case math.IsInf(value, -1):
		text = "-.inf"
	default:
		text = strconv.FormatFloat(value, 'g', -1, 64)
		if before, exponent, ok := strings.Cut(text, "e"); ok {
			sign := exponent[:1]
			digits := strings.TrimLeft(exponent[1:], "0")
			if digits == "" {
				digits = "0"
			}
			text = before + "e" + sign + digits
		} else if !strings.Contains(text, ".") {
			text += ".0"
		}
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: text}
}

func sourceMappingValue(mapping *yaml.Node, key string) *yaml.Node {
	mapping = resolveYAMLAlias(mapping)
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if got, ok := OKFString(mapping.Content[i]); ok && got == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func resolveYAMLAlias(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	return node
}

// NormalizeOKFYAMLStringNode selects serde-compatible quoting for a string.
func NormalizeOKFYAMLStringNode(value string, source *yaml.Node) *yaml.Node {
	tag := "!!str"
	if source = resolveYAMLAlias(source); source != nil && source.Kind == yaml.ScalarNode && source.Tag == "!!timestamp" {
		tag = "!!timestamp"
	}
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
	if strings.ContainsAny(value, "\r\n") {
		return node
	}
	encoded, err := yaml.Marshal(node)
	if err == nil {
		trimmed := strings.TrimSpace(string(encoded))
		if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
			node.Style = yaml.SingleQuotedStyle
		}
	}
	return node
}
