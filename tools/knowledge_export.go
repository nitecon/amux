// OKF bundle export follows agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"gopkg.in/yaml.v3"
)

// ExportKnowledgeBundle materializes one explicit bundle, or current synthesized
// concepts if source is empty, without replacing existing destination files.
func ExportKnowledgeBundle(ctx context.Context, gateway IndexGateway, project, directory, source, destination string, withIndex bool) (string, error) {
	return (CheckoutTools{}).ExportKnowledgeBundle(ctx, gateway, project, directory, source, destination, withIndex)
}

func (ops CheckoutTools) ExportKnowledgeBundle(ctx context.Context, gateway IndexGateway, project, directory, source, destination string, withIndex bool) (string, error) {
	if destination == "" || filepath.IsAbs(destination) || filepath.VolumeName(destination) != "" {
		return "", fmt.Errorf("export destination must be a relative checkout path")
	}
	for _, part := range strings.FieldsFunc(destination, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return "", fmt.Errorf("export destination cannot escape the checkout")
		}
	}
	root, err := resolveFilesystemPath(directory)
	if err != nil {
		return "", err
	}
	var bundle *KnowledgeBundle
	if source != "" {
		name, e := checkoutPath(directory, source)
		if e != nil {
			return "", e
		}
		bundle, err = LoadKnowledgeBundle(ctx, name)
	} else {
		if (gateway == nil) != (project == "") {
			return "", fmt.Errorf("synthesized export requires either a gateway project or a local checkout")
		}
		snapshot, e := ops.LoadKnowledgeSnapshot(ctx, gateway, project, directory, nil)
		if e != nil {
			return "", e
		}
		bundle = &KnowledgeBundle{Version: "0.2"}
		for _, r := range snapshot.Resources {
			if r.OriginID == "okf-synth" && r.Document != nil {
				bundle.Documents = append(bundle.Documents, *r.Document)
			}
		}
		if len(bundle.Documents) == 0 {
			return "", fmt.Errorf("no synthesized concepts available for the selected checkout")
		}
	}
	if err != nil {
		return "", err
	}
	files := make(map[string][]byte, len(bundle.Documents)+1)
	for _, doc := range bundle.Documents {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := knowledgeValidatePath(doc.ID); err != nil {
			return "", err
		}
		name := filepath.FromSlash(doc.ID)
		if _, exists := files[name]; exists {
			return "", fmt.Errorf("duplicate export path %q", doc.ID)
		}
		data, err := renderExportConcept(doc)
		if err != nil {
			return "", err
		}
		files[name] = []byte(data)
	}
	if withIndex {
		if _, exists := files["index.md"]; exists {
			return "", fmt.Errorf("generated index conflicts with source concept index.md")
		}
		files["index.md"] = []byte(renderExportIndex(bundle))
	}
	if err := storage.WriteNewFiles(ctx, root, destination, files); err != nil {
		return "", err
	}
	return fmt.Sprintf("Exported %d concepts to %s\n", len(bundle.Documents), destination), nil
}

func renderExportConcept(doc KnowledgeDocument) (string, error) {
	visiting := map[*yaml.Node]bool{}
	nodes := 0
	var clone func(*yaml.Node, int) (*yaml.Node, error)
	clone = func(source *yaml.Node, depth int) (*yaml.Node, error) {
		if source == nil || visiting[source] {
			return nil, fmt.Errorf("invalid or cyclic OKF YAML alias")
		}
		nodes++
		if depth > 32 || nodes > 10000 {
			return nil, fmt.Errorf("OKF YAML exceeds export complexity limit")
		}
		visiting[source] = true
		defer delete(visiting, source)
		if source.Kind == yaml.AliasNode {
			return clone(source.Alias, depth)
		}
		copy := *source
		copy.Style, copy.HeadComment, copy.LineComment, copy.FootComment, copy.Anchor = 0, "", "", "", ""
		if copy.Kind == yaml.ScalarNode && copy.Tag == "!!str" {
			copy.Style = memory.NormalizeOKFYAMLStringNode(copy.Value, source).Style
		}
		copy.Content = make([]*yaml.Node, 0, len(source.Content))
		for _, child := range source.Content {
			value, err := clone(child, depth+1)
			if err != nil {
				return nil, err
			}
			copy.Content = append(copy.Content, value)
		}
		return &copy, nil
	}
	cloned, err := clone(doc.Document.Metadata, 0)
	if err != nil {
		return "", err
	}
	node := *cloned
	node.Content = append([]*yaml.Node(nil), node.Content...)
	type pair struct{ k, v *yaml.Node }
	pairs := make([]pair, 0, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		pairs = append(pairs, pair{node.Content[i], node.Content[i+1]})
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].k.Value < pairs[j].k.Value })
	node.Content = node.Content[:0]
	for _, p := range pairs {
		node.Content = append(node.Content, p.k, p.v)
	}
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(&node); err != nil {
		return "", err
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	normalized, err := memory.NormalizeOKFYAMLIndent(out.String())
	if err != nil {
		return "", err
	}
	return "---\n" + normalized + "---\n" + doc.Document.Body, nil
}
func renderExportIndex(bundle *KnowledgeBundle) string {
	docs := append([]KnowledgeDocument(nil), bundle.Documents...)
	sort.SliceStable(docs, func(i, j int) bool {
		if docs[i].Kind != docs[j].Kind {
			return docs[i].Kind < docs[j].Kind
		}
		return docs[i].ID < docs[j].ID
	})
	var out strings.Builder
	fmt.Fprintf(&out, "---\nokf_version: \"%s\"\ntype: Index\ntitle: Knowledge Index\n---\n# Knowledge Index\n\n%d concepts.\n", bundle.Version, len(docs))
	kind := ""
	for _, doc := range docs {
		if doc.Kind != kind {
			kind = doc.Kind
			fmt.Fprintf(&out, "\n## %s\n\n", kind)
		}
		fmt.Fprintf(&out, "- [%s](/%s)\n", doc.Title, doc.ID)
	}
	return out.String()
}
