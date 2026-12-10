package tools

import (
	"context"
	"os"
	"reflect"
	"strings"
	"time"
)

const knowledgeAccessTimeout = 5 * time.Second

func knowledgeObservationDisabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("AGENT_TOOLS_OBSERVE")), "off")
}

// recordKnowledgeAccess records only resources selected by a successful
// checkout operation. A snapshot without a gateway client remains usable
// offline and reports access counts as unavailable.
func (snapshot *KnowledgeSnapshot) recordKnowledgeAccess(ctx context.Context, uris []string) map[string]KnowledgeAccessValue {
	if snapshot.index == nil {
		return nil
	}
	return recordKnowledgeAccess(ctx, snapshot.access, snapshot.index.ProjectIdent, uris)
}

func recordKnowledgeAccess(ctx context.Context, access KnowledgeAccessGateway, project string, uris []string) map[string]KnowledgeAccessValue {
	if access == nil || (reflect.ValueOf(access).Kind() == reflect.Ptr && reflect.ValueOf(access).IsNil()) || len(uris) == 0 || knowledgeObservationDisabled() || strings.TrimSpace(project) == "" || ctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, knowledgeAccessTimeout)
	defer cancel()
	seen := make(map[string]struct{}, len(uris))
	unique := make([]string, 0, len(uris))
	for _, uri := range uris {
		if uri == "" {
			return nil
		}
		if _, ok := seen[uri]; ok {
			continue
		}
		seen[uri] = struct{}{}
		unique = append(unique, uri)
	}
	response, err := access.KnowledgeAccess(ctx, project, KnowledgeAccessRequest{
		Resources: unique,
		Increment: true,
	})
	if err != nil {
		return nil
	}
	if response == nil {
		return nil
	}
	for _, uri := range unique {
		value, ok := response.Resources[uri]
		if !ok || value.AccessCount < 0 {
			return nil
		}
	}
	return response.Resources
}
