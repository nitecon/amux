package tools

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type knowledgeVerifier struct{ kind, actor string }

// knowledgeVerifiers follows the pinned OKF verified mapping. Non-string
// actors use the source's block-YAML representation as their identity.
func knowledgeVerifiers(doc KnowledgeDocument) ([]knowledgeVerifier, error) {
	node := knowledgeValue(doc.Document.Metadata, "verified")
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, nil
	}
	var result []knowledgeVerifier
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if customVerificationTag(key.Tag) {
			return nil, fmt.Errorf("tagged verification key cannot be converted to JSON")
		}
		if key.Tag != "!!str" || key.Value == "at" {
			continue
		}
		actor, ok := knowledgeScalar(value)
		resolved, err := verificationAliasTarget(value)
		if err != nil {
			return nil, err
		}
		if !ok && resolved.Kind == yaml.ScalarNode && customVerificationTag(resolved.Tag) {
			inner, err := verificationTaggedScalar(resolved)
			if err != nil {
				return nil, err
			}
			actor, ok = knowledgeScalar(inner)
		}
		if !ok {
			rendered, err := verificationYAML(value, 0, make(map[*yaml.Node]bool))
			if err != nil {
				return nil, err
			}
			actor = strings.TrimSpace(rendered)
		}
		if strings.TrimSpace(key.Value) == "" || strings.TrimSpace(actor) == "" {
			return nil, fmt.Errorf("verification actor and kind must not be empty")
		}
		result = append(result, knowledgeVerifier{kind: key.Value, actor: actor})
	}
	return result, nil
}

// verificationYAML emits the pinned block layout only for the actual
// verification-actor value, resolving aliases without altering source nodes.
func verificationYAML(node *yaml.Node, indent int, visiting map[*yaml.Node]bool) (string, error) {
	if node == nil {
		return "", fmt.Errorf("missing verification actor")
	}
	if visiting[node] {
		return "", fmt.Errorf("cyclic verification actor")
	}
	visiting[node] = true
	defer delete(visiting, node)
	if node.Kind == yaml.AliasNode {
		return verificationYAML(node.Alias, indent, visiting)
	}
	if customVerificationTag(node.Tag) {
		inner := *node
		if node.Kind == yaml.ScalarNode {
			parsed, err := verificationTaggedScalar(node)
			if err != nil {
				return "", err
			}
			inner = *parsed
		} else if node.Kind == yaml.MappingNode {
			inner.Tag = "!!map"
		} else if node.Kind == yaml.SequenceNode {
			inner.Tag = "!!seq"
		}
		value, err := verificationYAML(&inner, indent, visiting)
		if err != nil {
			return "", err
		}
		separator := " "
		if node.Kind != yaml.ScalarNode && len(node.Content) > 0 {
			separator = "\n"
		}
		return node.Tag + separator + value, nil
	}
	pad := strings.Repeat(" ", indent)
	switch node.Kind {
	case yaml.ScalarNode:
		if value, ok := knowledgeScalar(node); ok {
			return synthYAMLString(value, indent+2), nil
		}
		switch node.Tag {
		case "!!int", "!!float", "!!bool", "!!null":
		default:
			return "", fmt.Errorf("unsupported verification actor scalar tag %q", node.Tag)
		}
		var value any
		if err := node.Decode(&value); err != nil {
			return "", fmt.Errorf("decode verification actor: %w", err)
		}
		if number, ok := value.(float64); ok && !math.IsInf(number, 0) && !math.IsNaN(number) {
			absolute := math.Abs(number)
			if absolute != 0 && (absolute < 1e-5 || absolute >= 1e16) {
				text := strconv.FormatFloat(number, 'e', -1, 64)
				mantissa, exponent, _ := strings.Cut(text, "e")
				sign, digits := exponent[:1], strings.TrimLeft(exponent[1:], "0")
				if digits == "" {
					digits = "0"
				}
				if sign == "-" {
					return mantissa + "e-" + digits, nil
				}
				return mantissa + "e" + digits, nil
			}
			text := strconv.FormatFloat(number, 'f', -1, 64)
			if !strings.Contains(text, ".") {
				text += ".0"
			}
			return text, nil
		}
		raw, err := yaml.Marshal(value)
		if err != nil {
			return "", fmt.Errorf("render verification actor: %w", err)
		}
		return strings.TrimSpace(string(raw)), nil
	case yaml.MappingNode:
		if len(node.Content) == 0 {
			return "{}", nil
		}
		var out strings.Builder
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			if key.Kind != yaml.ScalarNode || key.Tag == "!!null" || customVerificationTag(key.Tag) {
				return "", fmt.Errorf("unsupported complex verification actor key")
			}
			k, err := verificationYAML(key, indent, visiting)
			if err != nil {
				return "", err
			}
			if strings.Contains(k, "\n") {
				return "", fmt.Errorf("unsupported multiline verification actor key")
			}
			resolved, err := verificationAliasTarget(value)
			if err != nil {
				return "", err
			}
			if resolved.Kind == yaml.MappingNode && len(resolved.Content) > 0 {
				v, err := verificationYAML(value, indent+2, visiting)
				if err != nil {
					return "", err
				}
				if out.Len()+len(pad)+len(k)+len(v)+3 > knowledgeMaxDocumentBytes {
					return "", fmt.Errorf("verification actor exceeds byte limit")
				}
				if customVerificationTag(resolved.Tag) {
					fmt.Fprintf(&out, "%s%s: %s\n", pad, k, v)
				} else {
					fmt.Fprintf(&out, "%s%s:\n%s\n", pad, k, v)
				}
			} else if resolved.Kind == yaml.SequenceNode && len(resolved.Content) > 0 {
				v, err := verificationYAML(value, indent, visiting)
				if err != nil {
					return "", err
				}
				if out.Len()+len(pad)+len(k)+len(v)+3 > knowledgeMaxDocumentBytes {
					return "", fmt.Errorf("verification actor exceeds byte limit")
				}
				if customVerificationTag(resolved.Tag) {
					fmt.Fprintf(&out, "%s%s: %s\n", pad, k, v)
				} else {
					fmt.Fprintf(&out, "%s%s:\n%s\n", pad, k, v)
				}
			} else {
				v, err := verificationYAML(value, indent, visiting)
				if err != nil {
					return "", err
				}
				if out.Len()+len(pad)+len(k)+len(v)+3 > knowledgeMaxDocumentBytes {
					return "", fmt.Errorf("verification actor exceeds byte limit")
				}
				fmt.Fprintf(&out, "%s%s: %s\n", pad, k, v)
			}
		}
		return strings.TrimSuffix(out.String(), "\n"), nil
	case yaml.SequenceNode:
		if len(node.Content) == 0 {
			return "[]", nil
		}
		var out strings.Builder
		for _, child := range node.Content {
			v, err := verificationYAML(child, indent+2, visiting)
			if err != nil {
				return "", err
			}
			resolved, err := verificationAliasTarget(child)
			if err != nil {
				return "", err
			}
			if resolved.Kind == yaml.MappingNode && len(resolved.Content) > 0 || resolved.Kind == yaml.SequenceNode && len(resolved.Content) > 0 {
				v = strings.TrimPrefix(v, strings.Repeat(" ", indent+2))
			}
			if out.Len()+len(pad)+len(v)+3 > knowledgeMaxDocumentBytes {
				return "", fmt.Errorf("verification actor exceeds byte limit")
			}
			fmt.Fprintf(&out, "%s- %s\n", pad, v)
		}
		return strings.TrimSuffix(out.String(), "\n"), nil
	default:
		return "", fmt.Errorf("unsupported verification actor YAML node")
	}
}

func customVerificationTag(tag string) bool {
	return strings.HasPrefix(tag, "!") && !strings.HasPrefix(tag, "!!")
}

func verificationTaggedScalar(node *yaml.Node) (*yaml.Node, error) {
	if node.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: node.Value}, nil
	}
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(node.Value), &document); err != nil {
		return nil, fmt.Errorf("decode tagged verification actor: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.ScalarNode {
		return nil, fmt.Errorf("invalid tagged verification actor")
	}
	return document.Content[0], nil
}

func verificationAliasTarget(node *yaml.Node) (*yaml.Node, error) {
	seen := make(map[*yaml.Node]bool)
	for node != nil && node.Kind == yaml.AliasNode {
		if seen[node] {
			return nil, fmt.Errorf("cyclic verification actor")
		}
		seen[node] = true
		node = node.Alias
	}
	if node == nil {
		return nil, fmt.Errorf("invalid verification actor alias")
	}
	return node, nil
}
