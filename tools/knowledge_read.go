package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Card returns the compact card for a resource in this checkout snapshot.
func (snapshot *KnowledgeSnapshot) Card(ctx context.Context, query string) (string, error) {
	return snapshot.card(ctx, query, false)
}

// CardJSON returns the full resource, its direct edges and access count.
func (snapshot *KnowledgeSnapshot) CardJSON(ctx context.Context, query string) (string, error) {
	return snapshot.card(ctx, query, true)
}

func (snapshot *KnowledgeSnapshot) card(ctx context.Context, query string, asJSON bool) (string, error) {
	item, err := snapshot.Resolve(query)
	if err != nil {
		return "", err
	}
	if item == nil {
		return "", fmt.Errorf("knowledge resource %q was not found", query)
	}
	card, err := snapshot.renderCard(ctx, item, nil, asJSON)
	if err != nil {
		return "", err
	}
	values := snapshot.recordKnowledgeAccess(ctx, []string{item.URI})
	value, available := values[item.URI]
	if !available {
		return card, nil
	}
	return snapshot.renderCard(ctx, item, &value, asJSON)
}

func knowledgeResourceData(raw json.RawMessage) (knowledgeGitResource, error) {
	var data knowledgeGitResource
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	err := dec.Decode(&data)
	return data, err
}

// Document resolves a resource as the pinned virtual-document reader does.
// Exact canonical URIs take precedence over other matching names.
func (snapshot *KnowledgeSnapshot) Document(query string) (string, error) {
	item, err := snapshot.documentResource(query)
	if err != nil {
		return "", err
	}
	return snapshot.renderDocument(item)
}

func (snapshot *KnowledgeSnapshot) documentResource(query string) (*KnowledgeResource, error) {
	matches := snapshot.knowledgeMatches(query)
	var item *KnowledgeResource
	for _, match := range matches {
		if match.URI == query {
			item = match
			break
		}
	}
	if item == nil && len(matches) == 1 {
		item = matches[0]
	}
	if item == nil && len(matches) > 1 {
		return nil, fmt.Errorf("knowledge resource %q is ambiguous", query)
	}
	if item == nil {
		return nil, fmt.Errorf("knowledge resource %q was not found", query)
	}
	if !item.HasDocument {
		return nil, fmt.Errorf("knowledge resource %q has no stored document", item.URI)
	}
	return item, nil
}

func (snapshot *KnowledgeSnapshot) renderDocument(item *KnowledgeResource) (string, error) {
	if item.Document != nil {
		return RenderKnowledgeDocument(*item.Document), nil
	}
	if len(item.Metadata) == 0 {
		return item.Body, nil
	}
	data, err := knowledgeResourceData(item.Metadata)
	if err != nil {
		return "", err
	}
	table := data.Tables["resource_versions"]
	if len(table.Rows) != 1 {
		return "", fmt.Errorf("knowledge resource %q has no stored document", item.URI)
	}
	row, err := importedCells(table, table.Rows[0])
	if err != nil {
		return "", err
	}
	cell, ok := row["raw_metadata"]
	if !ok || cell.Type == "null" {
		return item.Body, nil
	}
	if cell.Type != "text" {
		return "", fmt.Errorf("invalid imported resource frontmatter")
	}
	frontmatter, ok := cell.Value.(string)
	if !ok {
		return "", fmt.Errorf("invalid imported resource frontmatter")
	}
	return "---\n" + strings.TrimRight(frontmatter, "\n") + "\n---\n" + item.Body, nil
}

// ReadDocument returns a virtual resource or a line range from it.
func (snapshot *KnowledgeSnapshot) ReadDocument(ctx context.Context, query, lines string) (string, error) {
	item, err := snapshot.documentResource(query)
	if err != nil {
		return "", err
	}
	text, err := snapshot.renderDocument(item)
	if err != nil {
		return "", err
	}
	text, err = readTextRange(text, lines)
	if err != nil {
		return "", err
	}
	snapshot.recordKnowledgeAccess(ctx, []string{item.URI})
	return text, nil
}

// OutlineDocument returns the heading outline of a virtual resource.
func (snapshot *KnowledgeSnapshot) OutlineDocument(ctx context.Context, query string) (string, error) {
	item, err := snapshot.documentResource(query)
	if err != nil {
		return "", err
	}
	text, err := snapshot.renderDocument(item)
	if err != nil {
		return "", err
	}
	output := outlineText(text)
	snapshot.recordKnowledgeAccess(ctx, []string{item.URI})
	return output, nil
}

// SectionDocument returns a section of a virtual resource.
func (snapshot *KnowledgeSnapshot) SectionDocument(ctx context.Context, query, section string) (string, error) {
	item, err := snapshot.documentResource(query)
	if err != nil {
		return "", err
	}
	text, err := snapshot.renderDocument(item)
	if err != nil {
		return "", err
	}
	output, err := sectionText(text, query, section)
	if err != nil {
		return "", err
	}
	snapshot.recordKnowledgeAccess(ctx, []string{item.URI})
	return output, nil
}
