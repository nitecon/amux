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
	if transport == nil || strings.TrimSpace(project) == "" || ctx.Err() != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	response, err := transport.RetrieveMemories(ctx, project, RetrievalRequest{Query: project + " project decisions and conventions", Limit: 5})
	if err != nil || ctx.Err() != nil || response == nil {
		return ""
	}
	var out strings.Builder
	for i, result := range response.Results {
		if i == 5 {
			break
		}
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
		fmt.Fprintf(&out, "[%s: %s] %s\n", label, item.ProjectIdent, item.Content)
	}
	text := strings.ToValidUTF8(out.String(), "\uFFFD")
	if len(text) > 10000 {
		text = text[:10000]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text
}
