package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
)

var designReviewMCPTools = []storage.TaskTool{
	{Name: "design_review_create", Description: "Create a design-review artifact in the bound project. Creation is not deduplicated: inspect before retrying an uncertain outcome.", InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","minLength":1},"labels":{"type":"array","items":{"type":"string"}},"body":{"type":"string"},"body_format":{"type":"string"},"source_artifact_id":{"type":"string"},"source_artifact_version_id":{"type":"string"},"idempotency_key":{"type":"string"},"workflow_run_id":{"type":"string"}},"required":["title"],"additionalProperties":false}`)},
	{Name: "design_review_start_round", Description: "Start a review round; inspect the review before retrying an uncertain outcome.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"source_artifact_version_id":{"type":"string","minLength":1},"round_id":{"type":"string"},"participant_actor_ids":{"type":"array","items":{"type":"string"}},"read_set":{},"idempotency_key":{"type":"string"},"workflow_run_id":{"type":"string"}},"required":["id","source_artifact_version_id"],"additionalProperties":false}`)},
	{Name: "design_review_contribute", Description: "Add a contribution to a review round; inspect before retrying an uncertain outcome.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"run_id":{"type":"string","minLength":1},"phase":{"type":"string"},"role":{"type":"string"},"reviewed_version_id":{"type":"string"},"read_set":{},"body_format":{"type":"string"},"body":{"type":"string","minLength":1},"idempotency_key":{"type":"string"}},"required":["id","run_id","phase","body"],"additionalProperties":false}`)},
	{Name: "design_review_synthesize", Description: "Store review synthesis and optionally create a version; inspect before retrying an uncertain outcome.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"run_id":{"type":"string","minLength":1},"reviewed_version_id":{"type":"string"},"read_set":{},"body_format":{"type":"string"},"body":{"type":"string","minLength":1},"create_version":{"type":"boolean"},"version_label":{"type":"string"},"idempotency_key":{"type":"string"}},"required":["id","run_id","read_set","body"],"additionalProperties":false}`)},
	{Name: "design_review_state", Description: "Set review lifecycle or review state; a reused key can still apply a new state. Inspect before retrying an uncertain outcome.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"lifecycle_state":{"type":"string"},"review_state":{"type":"string"},"note":{"type":"string"},"idempotency_key":{"type":"string"},"workflow_run_id":{"type":"string"}},"required":["id"],"anyOf":[{"required":["lifecycle_state"]},{"required":["review_state"]}],"additionalProperties":false}`)},
	{Name: "design_review_contributions", Description: "List review contributions in the bound project.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"round_id":{"type":"string"},"phase":{"type":"string"},"role":{"type":"string"},"reviewed_version_id":{"type":"string"},"read_set_contains":{"type":"string"}},"required":["id"],"additionalProperties":false}`)},
}

func isDesignReviewMCP(name string) bool {
	for _, tool := range designReviewMCPTools {
		if tool.Name == name {
			return true
		}
	}
	return false
}
func callDesignReviewMCP(ctx context.Context, c *gatewayclient.Client, b worker.HandoffBinding, name string, raw json.RawMessage) storage.ToolResult {
	var a struct {
		ID                      string          `json:"id"`
		RunID                   string          `json:"run_id"`
		Title                   string          `json:"title"`
		Labels                  []string        `json:"labels"`
		Body                    *string         `json:"body"`
		BodyFormat              *string         `json:"body_format"`
		SourceArtifactID        *string         `json:"source_artifact_id"`
		SourceArtifactVersionID string          `json:"source_artifact_version_id"`
		RoundID                 *string         `json:"round_id"`
		Participants            []string        `json:"participant_actor_ids"`
		ReadSet                 json.RawMessage `json:"read_set"`
		Phase                   string          `json:"phase"`
		Role                    *string         `json:"role"`
		ReviewedVersionID       *string         `json:"reviewed_version_id"`
		CreateVersion           *bool           `json:"create_version"`
		VersionLabel            *string         `json:"version_label"`
		LifecycleState          *string         `json:"lifecycle_state"`
		ReviewState             *string         `json:"review_state"`
		Note                    *string         `json:"note"`
		ReadSetContains         string          `json:"read_set_contains"`
		Key                     string          `json:"idempotency_key"`
		Workflow                string          `json:"workflow_run_id"`
	}
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return localGatewayToolResult(nil, fmt.Errorf("review arguments must be an object"))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return localGatewayToolResult(nil, fmt.Errorf("invalid review arguments: %w", err))
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return localGatewayToolResult(nil, fmt.Errorf("review arguments require one object"))
	}
	opts := gatewayclient.ArtifactMutationOptions{IdempotencyKey: a.Key, WorkflowRunID: a.Workflow}
	var out any
	var err error
	body := ""
	if a.Body != nil {
		body = *a.Body
	}
	switch name {
	case "design_review_create":
		var source *string
		if a.SourceArtifactVersionID != "" {
			source = &a.SourceArtifactVersionID
		}
		out, err = c.CreateDesignReview(ctx, b.Project, b.Owner, gatewayclient.ReviewCreateInput{Title: a.Title, Labels: a.Labels, Body: a.Body, BodyFormat: a.BodyFormat, SourceArtifactID: a.SourceArtifactID, SourceArtifactVersionID: source}, opts)
	case "design_review_start_round":
		out, err = c.StartDesignReviewRound(ctx, b.Project, a.ID, b.Owner, gatewayclient.ReviewRoundInput{SourceArtifactVersionID: a.SourceArtifactVersionID, RoundID: a.RoundID, ParticipantActorIDs: a.Participants, ReadSet: a.ReadSet}, opts)
	case "design_review_contribute":
		out, err = c.ContributeDesignReview(ctx, b.Project, a.ID, a.RunID, b.Owner, gatewayclient.ReviewContributionInput{Phase: a.Phase, Role: a.Role, ReviewedVersionID: a.ReviewedVersionID, ReadSet: a.ReadSet, BodyFormat: a.BodyFormat, Body: body}, opts)
	case "design_review_synthesize":
		out, err = c.SynthesizeDesignReview(ctx, b.Project, a.ID, a.RunID, b.Owner, gatewayclient.ReviewSynthesisInput{ReviewedVersionID: a.ReviewedVersionID, ReadSet: a.ReadSet, BodyFormat: a.BodyFormat, Body: body, CreateVersion: a.CreateVersion, VersionLabel: a.VersionLabel}, opts)
	case "design_review_state":
		out, err = c.SetDesignReviewState(ctx, b.Project, a.ID, b.Owner, gatewayclient.ReviewStateInput{LifecycleState: a.LifecycleState, ReviewState: a.ReviewState, Note: a.Note}, opts)
	case "design_review_contributions":
		filter := storage.DesignReviewContributionFilter{Phase: a.Phase, ReadSetContains: a.ReadSetContains}
		if a.RoundID != nil {
			filter.RoundID = *a.RoundID
		}
		if a.Role != nil {
			filter.Role = *a.Role
		}
		if a.ReviewedVersionID != nil {
			filter.ReviewedVersionID = *a.ReviewedVersionID
		}
		out, err = c.DesignReviewContributions(ctx, b.Project, a.ID, b.Owner, filter)
	default:
		return localGatewayToolResult(nil, fmt.Errorf("unknown review tool"))
	}
	if err != nil {
		return localGatewayToolResult(nil, err)
	}
	return localGatewayToolResult(json.Marshal(out))
}
