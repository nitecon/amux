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
	item, err := snapshot.Resolve(query)
	if err != nil {
		return "", err
	}
	if item == nil {
		return "", fmt.Errorf("knowledge resource %q was not found", query)
	}
	return snapshot.renderCard(ctx, item)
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
		return "", fmt.Errorf("knowledge resource %q is ambiguous", query)
	}
	if item == nil {
		return "", fmt.Errorf("knowledge resource %q was not found", query)
	}
	if !item.HasDocument {
		return "", fmt.Errorf("knowledge resource %q has no stored document", item.URI)
	}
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
		return "", fmt.Errorf("knowledge resource %q has no stored document", query)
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
func (snapshot *KnowledgeSnapshot) ReadDocument(query, lines string) (string, error) {
	text, err := snapshot.Document(query)
	if err != nil {
		return "", err
	}
	return readTextRange(text, lines)
}

// OutlineDocument returns the heading outline of a virtual resource.
func (snapshot *KnowledgeSnapshot) OutlineDocument(query string) (string, error) {
	text, err := snapshot.Document(query)
	if err != nil {
		return "", err
	}
	return outlineText(text), nil
}

// SectionDocument returns a section of a virtual resource.
func (snapshot *KnowledgeSnapshot) SectionDocument(query, section string) (string, error) {
	text, err := snapshot.Document(query)
	if err != nil {
		return "", err
	}
	return sectionText(text, query, section)
}
