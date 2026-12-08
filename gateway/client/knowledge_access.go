package client

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/tools"
)

// KnowledgeAccess performs one request. A failed mutation response can be uncertain.
func (c *Client) KnowledgeAccess(ctx context.Context, project string, request tools.KnowledgeAccessRequest) (*tools.KnowledgeAccessResponse, error) {
	if project == "" || project != projectid.NormalizeIdent(project) {
		return nil, tools.ErrKnowledgeAccessRequest
	}
	if err := tools.ValidateKnowledgeAccessRequest(request); err != nil {
		return nil, err
	}
	want := make(map[string]bool)
	for _, uri := range request.Resources {
		want[uri] = true
	}
	for _, item := range request.Imports {
		want[item.ResourceURI] = true
	}
	var wire struct {
		Resources map[string]struct {
			Count         *int64 `json:"access_count"`
			BaselineKnown *bool  `json:"baseline_known"`
		} `json:"resources"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/projects/"+url.PathEscape(project)+"/knowledge/access", request, nil, &wire); err != nil {
		return nil, err
	}
	if wire.Resources == nil || len(wire.Resources) != len(want) {
		return nil, errors.New("knowledge access outcome uncertain: invalid gateway response")
	}
	result := &tools.KnowledgeAccessResponse{Resources: make(map[string]tools.KnowledgeAccessValue, len(want))}
	for key, value := range wire.Resources {
		if !want[key] || value.Count == nil || *value.Count < 0 || value.BaselineKnown == nil {
			return nil, errors.New("knowledge access outcome uncertain: invalid gateway response")
		}
		result.Resources[key] = tools.KnowledgeAccessValue{AccessCount: *value.Count, BaselineKnown: *value.BaselineKnown}
	}
	return result, nil
}
