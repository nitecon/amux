package memory

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// OKFDocument preserves a Markdown document's original YAML and body. Metadata
// is the parsed YAML mapping, including extension fields unknown to Amux.
type OKFDocument struct {
	RawFrontmatter string
	Body           string
	Metadata       *yaml.Node
}

// ParseOKFDocument parses shared OKF frontmatter syntax without imposing a
// caller's concept type, envelope, or document-size policy.
func ParseOKFDocument(document string) (OKFDocument, error) {
	var d OKFDocument
	if !utf8.ValidString(document) {
		return d, fmt.Errorf("OKF document is not valid UTF-8")
	}
	document = strings.TrimPrefix(document, "\ufeff")
	rest, ok := strings.CutPrefix(document, "---\n")
	if !ok {
		rest, ok = strings.CutPrefix(document, "---\r\n")
	}
	if !ok {
		return d, fmt.Errorf("OKF concept must begin with YAML frontmatter")
	}
	offset := 0
	var raw, body string
	terminated := false
	for _, line := range strings.SplitAfter(rest, "\n") {
		if strings.TrimRight(line, "\r\n") == "---" {
			raw = strings.TrimRight(rest[:offset], "\r\n")
			body = rest[offset+len(line):]
			terminated = true
			break
		}
		offset += len(line)
	}
	if !terminated {
		return d, fmt.Errorf("OKF frontmatter is not terminated")
	}
	metadata, err := ParseOKFFrontmatter(raw)
	if err != nil {
		return d, err
	}
	return OKFDocument{RawFrontmatter: raw, Body: body, Metadata: metadata}, nil
}

// ParseOKFFrontmatter parses a YAML mapping for callers whose document framing
// has different delimiter rules. It retains unknown fields and YAML nodes.
func ParseOKFFrontmatter(raw string) (*yaml.Node, error) {
	if !utf8.ValidString(raw) {
		return nil, fmt.Errorf("OKF frontmatter is not valid UTF-8")
	}
	var parsed yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("invalid OKF frontmatter: %w", err)
	}
	if len(parsed.Content) != 1 || parsed.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("OKF frontmatter must be a mapping")
	}
	if err := checkOKFYAMLKeys(parsed.Content[0], make(map[*yaml.Node]bool)); err != nil {
		return nil, err
	}
	return parsed.Content[0], nil
}

func checkOKFYAMLKeys(node *yaml.Node, seen map[*yaml.Node]bool) error {
	if node == nil || seen[node] {
		return nil
	}
	seen[node] = true
	if node.Kind == yaml.AliasNode {
		return checkOKFYAMLKeys(node.Alias, seen)
	}
	if node.Kind == yaml.MappingNode {
		keys := make(map[string]bool)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			identity, err := okfYAMLKeyIdentity(key, make(map[*yaml.Node]bool))
			if err != nil {
				return err
			}
			if keys[identity] {
				return fmt.Errorf("invalid OKF frontmatter: duplicate key %q", key.Value)
			}
			keys[identity] = true
		}
	}
	for _, child := range node.Content {
		if err := checkOKFYAMLKeys(child, seen); err != nil {
			return err
		}
	}
	return nil
}

func okfYAMLKeyIdentity(node *yaml.Node, visiting map[*yaml.Node]bool) (string, error) {
	if node == nil || visiting[node] {
		return "", fmt.Errorf("invalid OKF frontmatter: cyclic YAML key")
	}
	visiting[node] = true
	defer delete(visiting, node)
	if node.Kind == yaml.AliasNode {
		return okfYAMLKeyIdentity(node.Alias, visiting)
	}
	if node.Kind == yaml.ScalarNode {
		tag := node.Tag
		if _, ok := OKFString(node); ok {
			tag = "!!str"
		}
		value := node.Value
		if tag == "!!bool" {
			var boolean bool
			if err := node.Decode(&boolean); err == nil {
				value = strconv.FormatBool(boolean)
			}
		} else if tag == "!!int" {
			var number any
			if err := node.Decode(&number); err == nil {
				value = fmt.Sprint(number)
			}
		} else if tag == "!!null" {
			value = "null"
		} else if tag == "!!float" {
			var number float64
			if err := node.Decode(&number); err == nil {
				if number == 0 {
					number = 0
				}
				value = strconv.FormatFloat(number, 'g', -1, 64)
			}
		}
		return "s" + strconv.Quote(tag) + strconv.Quote(value), nil
	}
	parts := make([]string, 0, len(node.Content))
	for _, child := range node.Content {
		identity, err := okfYAMLKeyIdentity(child, visiting)
		if err != nil {
			return "", err
		}
		parts = append(parts, identity)
	}
	if node.Kind == yaml.MappingNode {
		pairs := make([]string, 0, len(parts)/2)
		for i := 0; i+1 < len(parts); i += 2 {
			pairs = append(pairs, strconv.Quote(parts[i])+strconv.Quote(parts[i+1]))
		}
		sort.Strings(pairs)
		return "m" + strconv.Quote(node.Tag) + strings.Join(pairs, ""), nil
	}
	var identity strings.Builder
	identity.WriteString("q")
	identity.WriteString(strconv.Quote(node.Tag))
	for _, part := range parts {
		identity.WriteString(strconv.Quote(part))
	}
	return identity.String(), nil
}

// OKFString reports scalars that the reference YAML codec treats as strings.
func OKFString(node *yaml.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node == nil || node.Kind != yaml.ScalarNode {
		return "", false
	}
	if node.Tag == "!!str" || node.Tag == "!!timestamp" {
		return node.Value, true
	}
	if node.Tag == "!!int" {
		value := strings.TrimPrefix(strings.TrimPrefix(node.Value, "+"), "-")
		if len(value) > 1 && value[0] == '0' && value[1] >= '0' && value[1] <= '9' {
			return node.Value, true
		}
	}
	return "", false
}

// RenderOKFDocument reconstructs the stored virtual document using the
// reference resource-document framing and the original frontmatter bytes.
func RenderOKFDocument(doc OKFDocument) string {
	return "---\n" + strings.TrimRight(doc.RawFrontmatter, "\n") + "\n---\n" + doc.Body
}
