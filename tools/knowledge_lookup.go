package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nitecon/amux/storage"
)

// CheckoutAuthoredKnowledge is the selected checkout's conventional authored
// bundle. Imported, observed and synthesized resources are separate sources.
type CheckoutAuthoredKnowledge struct {
	bundle        *KnowledgeBundle
	publicProject string
	origin        string
}

// LoadCheckoutAuthoredKnowledge validates the gateway checkout binding and
// loads .agents/knowledge as a fresh, read-only source snapshot.
func LoadCheckoutAuthoredKnowledge(ctx context.Context, gateway IndexGateway, project, directory string) (*CheckoutAuthoredKnowledge, error) {
	return (CheckoutTools{}).loadAuthoredKnowledge(ctx, gateway, project, directory)
}

func (ops CheckoutTools) loadAuthoredKnowledge(ctx context.Context, gateway IndexGateway, project, directory string) (*CheckoutAuthoredKnowledge, error) {
	index, err := ops.currentIndex(ctx, gateway, project, directory)
	if err != nil {
		return nil, err
	}
	return ops.loadCheckoutAuthoredKnowledge(ctx, index, directory)
}

func (ops CheckoutTools) loadCheckoutAuthoredKnowledge(ctx context.Context, index *storage.CodeIndex, directory string) (*CheckoutAuthoredKnowledge, error) {
	checkout, err := ops.indexedCheckout(ctx, index, directory)
	if err != nil {
		return nil, err
	}
	public, err := ops.graphPublicNamespace(ctx, checkout.Directory, index.Repository == "")
	if err != nil {
		return nil, err
	}
	name, err := checkoutPath(checkout.Directory, filepath.Join(".agents", "knowledge"))
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(name)
	if os.IsNotExist(err) {
		return &CheckoutAuthoredKnowledge{bundle: &KnowledgeBundle{}, publicProject: public}, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return &CheckoutAuthoredKnowledge{bundle: &KnowledgeBundle{}, publicProject: public}, nil
	}
	resolved, err := resolveFilesystemPath(name)
	if err != nil {
		return nil, err
	}
	if !knowledgeContained(checkout.Directory, resolved) {
		return nil, fmt.Errorf("conventional knowledge bundle is outside the selected checkout")
	}
	origin, err := filepath.Rel(checkout.Directory, resolved)
	if err != nil {
		return nil, err
	}
	bundle, err := LoadKnowledgeBundle(ctx, resolved)
	if err != nil {
		return nil, err
	}
	return &CheckoutAuthoredKnowledge{bundle: bundle, publicProject: public, origin: filepath.ToSlash(origin)}, nil
}

// Resolve returns an authored document and its opaque public URI. A nil
// document means no authored match; callers may have other resource sources.
func (k *CheckoutAuthoredKnowledge) Resolve(query string) (*KnowledgeDocument, string, error) {
	doc, err := ResolveAuthoredKnowledge(k.bundle, k.publicProject, k.origin, query)
	if err != nil || doc == nil {
		return nil, "", err
	}
	return doc, k.uri(doc.ID), nil
}

func (k *CheckoutAuthoredKnowledge) uri(id string) string {
	return "okf://" + k.publicProject + "/" + k.origin + "/" + id
}

// GraphAuthored traverses links from this authored bundle only. It does not
// merge imported resources or the synthesized code graph.
func (k *CheckoutAuthoredKnowledge) GraphAuthored(ctx context.Context, query string, options GraphOptions) (string, error) {
	if options.Direction == "" {
		options.Direction = "both"
	}
	if options.Direction != "in" && options.Direction != "out" && options.Direction != "both" {
		return "", fmt.Errorf("direction must be in, out, or both")
	}
	if options.Depth < 0 || options.Limit < 0 {
		return "", fmt.Errorf("graph depth and limit must be non-negative")
	}
	doc, uri, err := k.Resolve(query)
	if err != nil {
		return "", err
	}
	if doc == nil {
		return "", fmt.Errorf("authored knowledge resource %q was not found in the selected checkout", query)
	}
	graph, err := k.graph(ctx)
	if err != nil {
		return "", err
	}
	edges, err := graph.traverse(ctx, uri, options.Relation, options.Direction, options.Depth, options.Limit)
	if err != nil {
		return "", err
	}
	if len(edges) == 0 {
		return fmt.Sprintf("No matching relationships from %s\n", uri), nil
	}
	return renderGraphEdges(edges), nil
}

func (k *CheckoutAuthoredKnowledge) graph(ctx context.Context) (*codeGraph, error) {
	graph := &codeGraph{resources: map[string]struct{}{}, outgoing: map[string][]int{}, incoming: map[string][]int{}}
	docs := map[string]KnowledgeDocument{}
	for _, item := range k.bundle.Documents {
		docs[item.ID] = item
	}
	for _, item := range k.bundle.Documents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Bundle resolution indexes the last document for each canonical ID.
		current := docs[item.ID]
		delete(docs, item.ID)
		if current.ID == "" {
			continue
		}
		source := k.uri(current.ID)
		graph.resources[source] = struct{}{}
		for _, link := range current.Links {
			edge := graphEdge{source: source, rawTarget: link.Target, kind: "links_to", confidence: "extracted", line: link.Line, ordinal: len(graph.edges)}
			if link.External {
				edge.kind = "cites"
				edge.target = link.Target
				edge.confidence = "resolved"
			} else if link.ResolvedID != "" {
				edge.target = k.uri(link.ResolvedID)
				edge.confidence = "resolved"
			}
			graph.edges = append(graph.edges, edge)
			graph.outgoing[source] = append(graph.outgoing[source], edge.ordinal)
			if edge.target != "" {
				graph.incoming[edge.target] = append(graph.incoming[edge.target], edge.ordinal)
			}
		}
	}
	return graph, nil
}

// AuthoredKnowledgeDocument returns the original frontmatter and body.
func (k *CheckoutAuthoredKnowledge) AuthoredKnowledgeDocument(query string) (string, bool, error) {
	doc, _, err := k.Resolve(query)
	if err != nil || doc == nil {
		return "", false, err
	}
	return RenderKnowledgeDocument(*doc), true, nil
}
