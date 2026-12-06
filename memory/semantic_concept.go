package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	goldmarktext "github.com/yuin/goldmark/text"
	"gopkg.in/yaml.v3"
)

// semanticConcept is the codec's semantic view, independent of the gateway's
// separate revision-snapshot hash. The original document remains available for
// preservation-mode rendering.
type semanticConcept struct {
	fields map[string]any
	source OKFDocument
}

const okfCodecMaxDocumentBytes = 1 << 20

func semanticYAMLValue(node *yaml.Node, depth int, nodes *int, visiting map[*yaml.Node]bool) (any, error) {
	if depth > 32 {
		return nil, fmt.Errorf("OKF YAML depth exceeds 32")
	}
	*nodes++
	if *nodes > 10000 {
		return nil, fmt.Errorf("OKF YAML exceeds 10000 values")
	}
	if node.Kind == yaml.AliasNode {
		if node.Alias == nil || visiting[node.Alias] {
			return nil, fmt.Errorf("cyclic OKF YAML alias")
		}
		visiting[node.Alias] = true
		defer delete(visiting, node.Alias)
		// Aliases deserialize to the same value and do not add a YAML nesting level.
		*nodes--
		return semanticYAMLValue(node.Alias, depth, nodes, visiting)
	}
	switch node.Kind {
	case yaml.MappingNode:
		if node.Tag != "!!map" {
			return nil, fmt.Errorf("YAML tags are not supported")
		}
		result := make(map[string]any, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, ok := OKFString(node.Content[i])
			if !ok {
				return nil, fmt.Errorf("OKF frontmatter key must be a string")
			}
			v, err := semanticYAMLValue(node.Content[i+1], depth+1, nodes, visiting)
			if err != nil {
				return nil, err
			}
			result[key] = v
		}
		return result, nil
	case yaml.SequenceNode:
		if node.Tag != "!!seq" {
			return nil, fmt.Errorf("YAML tags are not supported")
		}
		result := make([]any, 0, len(node.Content))
		for _, child := range node.Content {
			v, err := semanticYAMLValue(child, depth+1, nodes, visiting)
			if err != nil {
				return nil, err
			}
			result = append(result, v)
		}
		return result, nil
	case yaml.ScalarNode:
		if value, ok := OKFString(node); ok {
			return value, nil
		}
		switch node.Tag {
		case "!!null":
			return nil, nil
		case "!!bool":
			var v bool
			if err := node.Decode(&v); err != nil {
				return nil, err
			}
			return v, nil
		case "!!int":
			var v any
			if err := node.Decode(&v); err != nil {
				return nil, err
			}
			switch n := v.(type) {
			case int:
				return int64(n), nil
			case int64:
				return n, nil
			case uint64:
				return n, nil
			default:
				return nil, fmt.Errorf("unsupported OKF integer")
			}
		case "!!float":
			var v float64
			if err := node.Decode(&v); err != nil {
				return nil, err
			}
			return v, nil
		default:
			return nil, fmt.Errorf("YAML tag %q is not supported", node.Tag)
		}
	default:
		return nil, fmt.Errorf("unsupported OKF YAML node")
	}
}

type semanticField struct {
	name, kind string
	required   bool
}

func semanticObject(value any, fields []semanticField) (map[string]any, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected mapping")
	}
	result := make(map[string]any, len(object))
	for k, v := range object {
		result[k] = v
	}
	for _, f := range fields {
		v, exists := result[f.name]
		if !exists || v == nil {
			if exists && v == nil && f.kind == "bool" {
				return nil, fmt.Errorf("%s must be a boolean", f.name)
			}
			if f.required {
				return nil, fmt.Errorf("missing required field %s", f.name)
			}
			delete(result, f.name)
			continue
		}
		switch f.kind {
		case "string":
			if _, ok := v.(string); !ok {
				return nil, fmt.Errorf("%s must be a string", f.name)
			}
		case "bool":
			if _, ok := v.(bool); !ok {
				return nil, fmt.Errorf("%s must be a boolean", f.name)
			}
		case "uint":
			switch n := v.(type) {
			case int64:
				if n < 0 {
					return nil, fmt.Errorf("%s must be unsigned", f.name)
				}
			case uint64:
			default:
				return nil, fmt.Errorf("%s must be unsigned", f.name)
			}
		}
	}
	return result, nil
}
func semanticStrings(value any, max int) ([]any, error) {
	a, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("expected string list")
	}
	if len(a) > max {
		return nil, fmt.Errorf("list exceeds %d entries", max)
	}
	for _, v := range a {
		if _, ok := v.(string); !ok {
			return nil, fmt.Errorf("expected string list")
		}
	}
	return a, nil
}
func semanticNested(value any, fields []semanticField) (map[string]any, error) {
	return semanticObject(value, fields)
}
func semanticWindow(value any) (map[string]any, error) {
	m, err := semanticNested(value, []semanticField{{"from", "string", true}, {"to", "string", true}})
	if err != nil {
		return nil, err
	}
	return map[string]any{"from": m["from"], "to": m["to"]}, nil
}
func semanticList(value any, fields []semanticField) ([]any, error) {
	return semanticListLimit(value, fields, 256)
}
func semanticListLimit(value any, fields []semanticField, limit int) ([]any, error) {
	a, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("expected list")
	}
	if len(a) > limit {
		return nil, fmt.Errorf("list exceeds %d entries", limit)
	}
	out := make([]any, 0, len(a))
	for _, v := range a {
		m, err := semanticNested(v, fields)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}
func semanticParseConcept(text string) (*semanticConcept, error) {
	if len(text) > okfCodecMaxDocumentBytes {
		return nil, fmt.Errorf("OKF document exceeds byte limit")
	}
	doc, err := ParseOKFDocument(text)
	if err != nil {
		return nil, err
	}
	if len(doc.RawFrontmatter) > 131072 {
		return nil, fmt.Errorf("OKF frontmatter exceeds byte limit")
	}
	aliases := 0
	for _, w := range strings.Fields(doc.RawFrontmatter) {
		if strings.HasPrefix(w, "*") {
			aliases++
		}
	}
	if aliases > 64 {
		return nil, fmt.Errorf("OKF aliases exceed limit")
	}
	count := 0
	raw, err := semanticYAMLValue(doc.Metadata, 0, &count, map[*yaml.Node]bool{})
	if err != nil {
		return nil, err
	}
	source := raw.(map[string]any)
	// Known semantic keys are always present, including null optionals.
	fields := map[string]any{"type": nil, "title": nil, "description": nil, "resource": nil, "tags": []any{}, "sources": []any{}, "usage_window": nil, "generated": nil, "verified": []any{}, "status": "stable", "stale_after": nil, "runtime": nil, "parameters": []any{}, "computation": nil, "executor": nil, "attester": nil, "x-agent-memory": nil, "body": doc.Body}
	extensions := make(map[string]any)
	optionalStrings := map[string]bool{"title": true, "description": true, "resource": true, "stale_after": true, "runtime": true, "computation": true}
	for k, v := range source {
		if optionalStrings[k] || k == "type" || k == "status" {
			if v != nil {
				if _, ok := v.(string); !ok {
					return nil, fmt.Errorf("OKF field `%s` has an invalid shape: expected a string", k)
				}
				fields[k] = v
			}
			continue
		}
		switch k {
		case "tags":
			if v == nil {
				continue
			}
			a, e := semanticStrings(v, 256)
			if e != nil {
				return nil, e
			}
			seen := map[string]bool{}
			tags := []any{}
			for _, t := range a {
				s := strings.TrimSpace(t.(string))
				if s != "" && !seen[s] {
					tags = append(tags, s)
					seen[s] = true
				}
			}
			fields[k] = tags
		case "sources":
			if v == nil {
				continue
			}
			a, e := semanticList(v, []semanticField{{"id", "string", false}, {"resource", "string", true}, {"title", "string", false}, {"author", "string", false}, {"usage_count", "uint", false}, {"last_modified", "string", false}})
			if e != nil {
				return nil, e
			}
			ids := map[string]bool{}
			for _, item := range a {
				m := item.(map[string]any)
				if strings.TrimSpace(m["resource"].(string)) == "" {
					return nil, fmt.Errorf("empty source resource")
				}
				if id, ok := m["id"].(string); ok {
					if strings.TrimSpace(id) == "" || ids[id] {
						return nil, fmt.Errorf("invalid source ID")
					}
					ids[id] = true
				}
				if window, ok := m["usage_window"]; ok {
					if window == nil {
						delete(m, "usage_window")
						continue
					}
					w, e := semanticWindow(window)
					if e != nil {
						return nil, e
					}
					m["usage_window"] = w
				}
			}
			fields[k] = a
		case "usage_window":
			if v != nil {
				m, e := semanticWindow(v)
				if e != nil {
					return nil, e
				}
				fields[k] = m
			}
		case "generated":
			if v != nil {
				m, e := semanticNested(v, []semanticField{{"by", "string", true}, {"at", "string", false}})
				if e != nil {
					return nil, e
				}
				if strings.TrimSpace(m["by"].(string)) == "" {
					return nil, fmt.Errorf("empty generated by")
				}
				fields[k] = m
			}
		case "verified":
			if _, ok := v.(map[string]any); ok {
				v = []any{v}
			}
			a, e := semanticList(v, []semanticField{{"by", "string", true}, {"at", "string", true}})
			if e != nil {
				return nil, e
			}
			for _, item := range a {
				m := item.(map[string]any)
				if strings.TrimSpace(m["by"].(string)) == "" || strings.TrimSpace(m["at"].(string)) == "" {
					return nil, fmt.Errorf("empty verification")
				}
			}
			fields[k] = a
		case "parameters":
			if v != nil {
				a, e := semanticList(v, []semanticField{{"name", "string", true}, {"type", "string", true}, {"required", "bool", false}})
				if e != nil {
					return nil, e
				}
				for _, item := range a {
					m := item.(map[string]any)
					if _, ok := m["required"]; !ok {
						m["required"] = false
					}
				}
				fields[k] = a
			}
		case "executor":
			if v != nil {
				m, e := semanticNested(v, []semanticField{{"resource", "string", true}})
				if e != nil {
					return nil, e
				}
				if receipt, ok := m["receipt"]; ok {
					if receipt == nil {
						delete(m, "receipt")
						fields[k] = m
						continue
					}
					a, e := semanticStrings(receipt, 10000)
					if e != nil {
						return nil, e
					}
					if len(a) == 0 {
						delete(m, "receipt")
					}
				}
				fields[k] = m
			}
		case "attester":
			if v != nil {
				m, e := semanticNested(v, []semanticField{{"resource", "string", true}})
				if e != nil {
					return nil, e
				}
				fields[k] = m
			}
		case "x-agent-memory":
			if v != nil {
				m, e := semanticNested(v, []semanticField{{"id", "string", false}, {"revision", "uint", false}, {"memory_type", "string", false}, {"project", "string", false}, {"scope", "string", false}})
				if e != nil {
					return nil, e
				}
				if edges, ok := m["edges"]; ok {
					if edges == nil {
						delete(m, "edges")
						fields[k] = m
						continue
					}
					if list, ok := edges.([]any); ok {
						for _, item := range list {
							if edge, ok := item.(map[string]any); ok {
								if relation, exists := edge["relation"]; exists && relation == nil {
									return nil, fmt.Errorf("edge relation must be a string")
								}
							}
						}
					}
					a, e := semanticListLimit(edges, []semanticField{{"target", "string", true}, {"relation", "string", false}, {"confidence", "string", false}}, 10000)
					if e != nil {
						return nil, e
					}
					for _, item := range a {
						edge := item.(map[string]any)
						if _, ok := edge["relation"]; !ok {
							edge["relation"] = "links_to"
						}
					}
					if len(a) == 0 {
						delete(m, "edges")
					} else {
						m["edges"] = a
					}
				}
				fields[k] = m
			}
		default:
			if strings.TrimSpace(k) == "" {
				return nil, fmt.Errorf("empty extension key")
			}
			extensions[k] = v
		}
	}
	typ, ok := fields["type"].(string)
	if !ok || strings.TrimSpace(typ) == "" {
		return nil, fmt.Errorf("OKF field `type` is required and must be non-empty")
	}
	status := fields["status"].(string)
	if status != "stable" && status != "draft" && status != "deprecated" {
		return nil, fmt.Errorf("invalid OKF status")
	}
	if typ == "Attested Computation" && (fields["runtime"] == nil || fields["runtime"] == "") {
		return nil, fmt.Errorf("OKF field `runtime` has an invalid shape: is required for `type: Attested Computation`")
	}
	links := 0
	parsed := goldmark.DefaultParser().Parse(goldmarktext.NewReader([]byte(doc.Body)))
	_ = ast.Walk(parsed, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && (node.Kind() == ast.KindLink || node.Kind() == ast.KindAutoLink) {
			links++
		}
		return ast.WalkContinue, nil
	})
	if links > 2048 {
		return nil, fmt.Errorf("OKF markdown link limit exceeded: %d > 2048", links)
	}
	fields["extensions"] = extensions
	return &semanticConcept{fields: fields, source: doc}, nil
}
func (c *semanticConcept) codecHash() (string, error) {
	data, err := semanticJSON(c.fields)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
