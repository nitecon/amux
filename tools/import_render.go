package tools

import (
	"context"
	"fmt"
	"strings"
)

// AuthoredKnowledgeCard returns a compact card for the selected checkout bundle.
func (catalog *CheckoutAuthoredKnowledge) AuthoredKnowledgeCard(query string) (string, error) {
	doc, uri, err := catalog.Resolve(query)
	if err != nil {
		return "", err
	}
	if doc == nil {
		return "", fmt.Errorf("authored knowledge resource %q was not found in the selected checkout", query)
	}
	return renderKnowledgeCard(uri, doc.Title, doc.Kind, doc.Status, "repository", "repository", catalog.origin, doc.Description, doc.Document.Body), nil
}

// Card returns a compact card while retaining the imported source URI.
func (catalog *ImportedKnowledge) Card(ctx context.Context, query string) (string, error) {
	return catalog.card(ctx, query, false)
}

// CardJSON returns the full imported resource and its direct edges.
func (catalog *ImportedKnowledge) CardJSON(ctx context.Context, query string) (string, error) {
	return catalog.card(ctx, query, true)
}

func (catalog *ImportedKnowledge) card(ctx context.Context, query string, asJSON bool) (string, error) {
	item, err := catalog.Resolve(query)
	if err != nil {
		return "", err
	}
	if item == nil {
		return "", fmt.Errorf("imported knowledge resource %q was not found", query)
	}
	graph, err := catalog.graph(ctx)
	if err != nil {
		return "", err
	}
	snapshot := &KnowledgeSnapshot{graph: graph}
	for _, candidate := range catalog.Resources {
		resource, err := importedSnapshotResource(candidate)
		if err != nil {
			return "", err
		}
		snapshot.Resources = append(snapshot.Resources, resource)
	}
	resource, err := importedSnapshotResource(*item)
	if err != nil {
		return "", err
	}
	return snapshot.renderCard(ctx, &resource, nil, asJSON)
}

func renderKnowledgeCard(uri, title, kind, status, authority, origin, originID string, description *string, body string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# %s\nuri: %s\nkind: %s · authority: %s · lifecycle: %s\norigin: %s:%s\n", title, uri, kind, authority, status, origin, originID)
	if description != nil && strings.TrimSpace(*description) != "" {
		fmt.Fprintf(&out, "\n%s\n", strings.TrimSpace(*description))
	}
	trimmed := strings.TrimSpace(body)
	if first, rest, ok := strings.Cut(trimmed, "\n"); ok && strings.TrimSpace(first) == "# "+title {
		trimmed = strings.TrimSpace(rest)
	} else if trimmed == "# "+title {
		trimmed = ""
	}
	if trimmed != "" {
		fmt.Fprintf(&out, "\n%s\n", trimmed)
	}
	return out.String()
}
