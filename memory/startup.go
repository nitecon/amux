package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type RetrievalTransport interface {
	RetrieveMemories(context.Context, string, RetrievalRequest) (*RetrievalResponse, error)
}

// recallBudget bounds how long recall may delay a session start or a turn.
// Warm gateway searches are expected to finish within half of it.
const recallBudget = 5 * time.Second

// StartupRecall retrieves bounded native recall; failures never block guidance.
func StartupRecall(ctx context.Context, transport RetrievalTransport, project string) string {
	recall, _ := retrieveRecall(ctx, transport, project, project+" project decisions and conventions")
	return recall
}

// TurnRecall retrieves context for the original accepted prompt without
// changing the durable command or requiring a successful retrieval. A non-nil
// error means the turn runs without memory because retrieval failed or
// exceeded its budget; a turn that is itself canceled reports nothing.
func TurnRecall(ctx context.Context, transport RetrievalTransport, project, prompt string) (string, error) {
	if strings.TrimSpace(prompt) == "" {
		return "", nil
	}
	return retrieveRecall(ctx, transport, project, boundedRecallText(prompt, searchMaxQueryBytes))
}

func retrieveRecall(parent context.Context, transport RetrievalTransport, project, query string) (string, error) {
	if transport == nil || strings.TrimSpace(project) == "" || parent.Err() != nil {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(parent, recallBudget)
	defer cancel()
	response, err := transport.RetrieveMemories(ctx, project, RetrievalRequest{Query: query, Limit: 5})
	switch {
	case parent.Err() != nil:
		return "", nil
	case ctx.Err() != nil:
		return "", fmt.Errorf("memory recall exceeded its %s budget", recallBudget)
	case err != nil:
		return "", fmt.Errorf("memory recall failed: %w", err)
	case response == nil:
		return "", errors.New("memory recall returned no response")
	}
	results := response.Results
	if len(results) > 5 {
		results = results[:5]
	}
	return FormatRecall(project, results), nil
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
