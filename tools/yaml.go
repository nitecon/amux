package tools

import "gopkg.in/yaml.v3"

// decodeYAML preserves date-like scalar text as the reference YAML-to-JSON
// conversion does. Aliases point to nodes already visited through Content.
func decodeYAML(data []byte, value any) error {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return err
	}
	var visit func(*yaml.Node)
	visit = func(node *yaml.Node) {
		if node.Kind == yaml.ScalarNode && node.Tag == "!!timestamp" {
			node.Tag = "!!str"
		}
		for _, child := range node.Content {
			visit(child)
		}
	}
	visit(&root)
	return root.Decode(value)
}
