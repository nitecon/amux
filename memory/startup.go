package memory

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type RetrievalTransport interface {
	RetrieveMemories(context.Context, string, RetrievalRequest) (*RetrievalResponse, error)
}

// StartupRecall retrieves bounded native recall; failures never block guidance.
func StartupRecall(ctx context.Context, transport RetrievalTransport, project string) string {
	return retrieveRecall(ctx, transport, project, project+" project decisions and conventions")
}

// TurnRecall retrieves context for the original accepted prompt without
// changing the durable command or requiring a successful retrieval.
func TurnRecall(ctx context.Context, transport RetrievalTransport, project, prompt string) string {
	if strings.TrimSpace(prompt) == "" {
		return ""
	}
	return retrieveRecall(ctx, transport, project, boundedRecallText(prompt, searchMaxQueryBytes))
}

func retrieveRecall(ctx context.Context, transport RetrievalTransport, project, query string) string {
	if transport == nil || strings.TrimSpace(project) == "" || ctx.Err() != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	response, err := transport.RetrieveMemories(ctx, project, RetrievalRequest{Query: query, Limit: 5})
	if err != nil || ctx.Err() != nil || response == nil {
		return ""
	}
	results := response.Results
	if len(results) > 5 {
		results = results[:5]
	}
	return FormatRecall(project, results)
}

// FormatRecall renders scope-labeled current results, bounded to 10,000 UTF-8 bytes.
func FormatRecall(project string, results []RetrievalResult) string {
	var out strings.Builder
	for _, result := range results {
		item := result.Memory
		if item.Tombstone || strings.TrimSpace(item.Content) == "" || item.ProjectIdent == "" {
			continue
		}
		label := "prior art"
		if item.ProjectIdent == GlobalScopeIdent {
			label = "global"
		} else if item.ProjectIdent == project {
			label = "bound project"
		}
		graph := ""
		if result.GraphRelation != nil {
			distance := 1
			if result.GraphDistance != nil {
				distance = *result.GraphDistance
			}
			graph = fmt.Sprintf(" [neighbor=%s@%d]", *result.GraphRelation, distance)
		}
		fmt.Fprintf(&out, "[%s: %s]%s %s\n", label, item.ProjectIdent, graph, item.Content)
	}
	return boundedRecallText(out.String(), 10000)
}

func boundedRecallText(text string, limit int) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	if len(text) > limit {
		text = text[:limit]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text
}
