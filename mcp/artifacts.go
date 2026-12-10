package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker"
)

var artifactMCPTools = []storage.TaskTool{
	{Name: "artifact_list", Description: "List artifacts in the bound project.", InputSchema: json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string"},"subkind":{"type":"string"},"status":{"type":"string"},"label":{"type":"string"},"actor":{"type":"string"},"query":{"type":"string"}},"additionalProperties":false}`)},
	{Name: "artifact_get", Description: "Read a bound-project artifact and its current and accepted versions.", InputSchema: artifactIDSchema},
	{Name: "artifact_versions", Description: "List an artifact's immutable versions.", InputSchema: artifactIDSchema},
	{Name: "artifact_diff", Description: "Compare two artifact versions.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"from_version_id":{"type":"string","minLength":1},"to_version_id":{"type":"string","minLength":1}},"required":["id","from_version_id","to_version_id"],"additionalProperties":false}`)},
	{Name: "artifact_comments", Description: "List comments for a bound-project artifact.", InputSchema: artifactIDSchema},
	{Name: "artifact_comment_add", Description: "Add an artifact comment. Inspect comments before retrying an uncertain write.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"body":{"type":"string","minLength":1},"target_kind":{"type":"string"},"target_id":{"type":"string"},"child_address":{"type":"string"},"parent_comment_id":{"type":"string"},"idempotency_key":{"type":"string"},"workflow_run_id":{"type":"string"}},"required":["id","body"],"additionalProperties":false}`)},
	{Name: "artifact_comment_resolve", Description: "Resolve an artifact comment. Inspect comments before retrying an uncertain write.", InputSchema: artifactCommentNoteSchema},
	{Name: "artifact_comment_reopen", Description: "Reopen an artifact comment. Inspect comments before retrying an uncertain write.", InputSchema: artifactCommentNoteSchema},
}
var artifactIDSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1}},"required":["id"],"additionalProperties":false}`)
var artifactCommentNoteSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"comment_id":{"type":"string","minLength":1},"note":{"type":"string"},"idempotency_key":{"type":"string"},"workflow_run_id":{"type":"string"}},"required":["id","comment_id"],"additionalProperties":false}`)

func isArtifactMCP(name string) bool {
	for _, tool := range artifactMCPTools {
		if tool.Name == name {
			return true
		}
	}
	return false
}
func callArtifactMCP(ctx context.Context, c *gatewayclient.Client, b worker.HandoffBinding, name string, raw json.RawMessage) storage.ToolResult {
	var a struct {
		ID              string  `json:"id"`
		From            string  `json:"from_version_id"`
		To              string  `json:"to_version_id"`
		Kind            string  `json:"kind"`
		Subkind         string  `json:"subkind"`
		Status          string  `json:"status"`
		Label           string  `json:"label"`
		Actor           string  `json:"actor"`
		Query           string  `json:"query"`
		Body            string  `json:"body"`
		TargetKind      string  `json:"target_kind"`
		TargetID        string  `json:"target_id"`
		ChildAddress    *string `json:"child_address"`
		ParentCommentID *string `json:"parent_comment_id"`
		CommentID       string  `json:"comment_id"`
		Note            *string `json:"note"`
		Key             string  `json:"idempotency_key"`
		Workflow        string  `json:"workflow_run_id"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return localGatewayToolResult(nil, fmt.Errorf("artifact arguments must be an object"))
	}
	if err := decoder.Decode(&a); err != nil {
		return localGatewayToolResult(nil, fmt.Errorf("invalid artifact arguments: %w", err))
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return localGatewayToolResult(nil, fmt.Errorf("artifact arguments require one object"))
	}
	var out any
	var err error
	opts := gatewayclient.ArtifactMutationOptions{IdempotencyKey: a.Key, WorkflowRunID: a.Workflow}
	switch name {
	case "artifact_list":
		out, err = c.ListArtifacts(ctx, b.Project, b.Owner, storage.ArtifactFilters{Kind: a.Kind, Subkind: a.Subkind, LifecycleState: a.Status, Label: a.Label, ActorID: a.Actor, Query: a.Query})
	case "artifact_get":
		out, err = c.GetArtifact(ctx, b.Project, a.ID, b.Owner)
	case "artifact_versions":
		out, err = c.ArtifactVersions(ctx, b.Project, a.ID, b.Owner)
	case "artifact_diff":
		out, err = c.DiffArtifact(ctx, b.Project, a.ID, a.From, a.To, b.Owner)
	case "artifact_comments":
		out, err = c.ArtifactComments(ctx, b.Project, a.ID, b.Owner)
	case "artifact_comment_add":
		var kind, target string
		kind, target, err = tools.ArtifactCommentTarget(a.ID, a.TargetKind, a.TargetID)
		if err == nil {
			out, err = c.AddArtifactComment(ctx, b.Project, a.ID, b.Owner, gatewayclient.ArtifactCommentInput{TargetKind: kind, TargetID: target, Body: a.Body, ChildAddress: a.ChildAddress, ParentCommentID: a.ParentCommentID}, opts)
		}
	case "artifact_comment_resolve":
		out, err = c.ResolveArtifactComment(ctx, b.Project, a.ID, a.CommentID, b.Owner, gatewayclient.ArtifactCommentNote{Note: a.Note}, opts)
	case "artifact_comment_reopen":
		out, err = c.ReopenArtifactComment(ctx, b.Project, a.ID, a.CommentID, b.Owner, gatewayclient.ArtifactCommentNote{Note: a.Note}, opts)
	default:
		return localGatewayToolResult(nil, fmt.Errorf("unknown artifact tool"))
	}
	if err != nil {
		return localGatewayToolResult(nil, err)
	}
	return localGatewayToolResult(json.Marshal(out))
}
