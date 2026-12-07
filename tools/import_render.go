package tools

import (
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
func (catalog *ImportedKnowledge) Card(query string) (string, error) {
	item, err := catalog.Resolve(query)
	if err != nil {
		return "", err
	}
	if item == nil {
		return "", fmt.Errorf("imported knowledge resource %q was not found", query)
	}
	row, err := importedKnowledgeRow(item.data.Tables["resources"], "id", item.SourceID)
	if err != nil {
		return "", err
	}
	authority, err := importedText(row, "authority")
	if err != nil {
		return "", err
	}
	origin, err := importedText(row, "origin_kind")
	if err != nil {
		return "", err
	}
	originID, err := importedText(row, "origin_id")
	if err != nil {
		return "", err
	}
	var description *string
	if cell, ok := row["description"]; ok && cell.Type == "text" {
		if value, ok := cell.Value.(string); ok {
			description = &value
		}
	}
	return renderKnowledgeCard(item.URI, item.Title, item.Kind, item.Status, authority, origin, originID, description, string(item.Body)), nil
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
