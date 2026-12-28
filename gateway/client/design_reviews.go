package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

type ReviewCreateInput struct {
	ActorDisplayName        *string  `json:"actor_display_name,omitempty"`
	Title                   string   `json:"title"`
	Labels                  []string `json:"labels,omitempty"`
	Body                    *string  `json:"body,omitempty"`
	BodyFormat              *string  `json:"body_format,omitempty"`
	SourceArtifactID        *string  `json:"source_artifact_id,omitempty"`
	SourceArtifactVersionID *string  `json:"source_artifact_version_id,omitempty"`
}
type ReviewRoundInput struct {
	ActorDisplayName        *string         `json:"actor_display_name,omitempty"`
	SourceArtifactVersionID string          `json:"source_artifact_version_id"`
	RoundID                 *string         `json:"round_id,omitempty"`
	ParticipantActorIDs     []string        `json:"participant_actor_ids,omitempty"`
	ReadSet                 json.RawMessage `json:"read_set,omitempty"`
}
type ReviewContributionInput struct {
	ActorDisplayName  *string         `json:"actor_display_name,omitempty"`
	Phase             string          `json:"phase"`
	Role              *string         `json:"role,omitempty"`
	ReviewedVersionID *string         `json:"reviewed_version_id,omitempty"`
	ReadSet           json.RawMessage `json:"read_set,omitempty"`
	BodyFormat        *string         `json:"body_format,omitempty"`
	Body              string          `json:"body"`
}
type ReviewSynthesisInput struct {
	ActorDisplayName  *string         `json:"actor_display_name,omitempty"`
	ReviewedVersionID *string         `json:"reviewed_version_id,omitempty"`
	ReadSet           json.RawMessage `json:"read_set"`
	BodyFormat        *string         `json:"body_format,omitempty"`
	Body              string          `json:"body"`
	CreateVersion     *bool           `json:"create_version,omitempty"`
	VersionLabel      *string         `json:"version_label,omitempty"`
}
type ReviewStateInput struct {
	ActorDisplayName *string `json:"actor_display_name,omitempty"`
	LifecycleState   *string `json:"lifecycle_state,omitempty"`
	ReviewState      *string `json:"review_state,omitempty"`
	Note             *string `json:"note,omitempty"`
}
type ReviewCreated struct {
	Artifact storage.Artifact         `json:"artifact"`
	Version  *storage.ArtifactVersion `json:"version"`
}
type ReviewRound struct {
	WorkflowRun *storage.WorkflowRun `json:"workflow_run"`
	Artifact    *storage.Artifact    `json:"artifact"`
}
type ReviewSynthesis struct {
	Contribution *storage.ArtifactContribution `json:"contribution"`
	Version      *storage.ArtifactVersion      `json:"version"`
	Artifact     *storage.Artifact             `json:"artifact"`
}
type ReviewState struct {
	Artifact     *storage.Artifact             `json:"artifact"`
	Contribution *storage.ArtifactContribution `json:"contribution"`
}

func reviewPath(project string, ids ...string) (string, string, error) {
	project = projectid.NormalizeIdent(project)
	if project == "" {
		return "", "", fmt.Errorf("project is required")
	}
	path := "/v1/projects/" + url.PathEscape(project) + "/design-reviews"
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return "", "", fmt.Errorf("review identifier is required")
		}
		path += "/" + url.PathEscape(id)
	}
	return path, project, nil
}
func reviewWrite[T any](ctx context.Context, c *Client, project, path string, origin agent.Origin, scope string, body any, options ArtifactMutationOptions) (*ArtifactMutation[T], error) {
	actor, h, key, system, err := artifactMutationHeaders(project, origin, scope, options)
	if err != nil {
		return nil, err
	}
	var out ArtifactMutation[T]
	if err = c.doTaskGoalLimitWithHeaders(ctx, http.MethodPost, path, body, actor, nil, &out, 5<<20, h); err != nil {
		return nil, fmt.Errorf("design review outcome not confirmed; inspect the review before retrying: %w", err)
	}
	if !validArtifactProvenance(out.Provenance, actor, key, system) {
		return nil, fmt.Errorf("design review outcome uncertain; inspect the review before retrying")
	}
	return &out, nil
}
func reviewUncertain() error {
	return fmt.Errorf("design review outcome uncertain; inspect the review before retrying")
}
func (c *Client) CreateDesignReview(ctx context.Context, project string, origin agent.Origin, input ReviewCreateInput, options ArtifactMutationOptions) (*ArtifactMutation[ReviewCreated], error) {
	path, project, err := reviewPath(project)
	if err != nil {
		return nil, err
	}
	out, err := reviewWrite[ReviewCreated](ctx, c, project, path, origin, "artifact.write artifact_version.create", input, options)
	if err != nil {
		return nil, err
	}
	a, v, p := out.Data.Artifact, out.Data.Version, out.Provenance
	if a.ProjectIdent != project || a.ArtifactID == "" || a.Kind != "design_review" ||
		p.Generated.ArtifactID != a.ArtifactID ||
		(v != nil && (v.ArtifactID != a.ArtifactID || p.Generated.ArtifactVersionID == nil || *p.Generated.ArtifactVersionID != v.ArtifactVersionID)) ||
		(v == nil && p.Generated.ArtifactVersionID != nil) {
		return nil, reviewUncertain()
	}
	return out, nil
}
func (c *Client) StartDesignReviewRound(ctx context.Context, project, id string, origin agent.Origin, input ReviewRoundInput, options ArtifactMutationOptions) (*ArtifactMutation[ReviewRound], error) {
	path, project, err := reviewPath(project, id)
	if err != nil {
		return nil, err
	}
	out, err := reviewWrite[ReviewRound](ctx, c, project, path+"/rounds", origin, "workflow_run.start artifact.write", input, options)
	if err != nil {
		return nil, err
	}
	d, p := out.Data, out.Provenance
	if d.Artifact == nil || d.Artifact.ArtifactID != id || d.Artifact.ProjectIdent != project ||
		d.WorkflowRun == nil || d.WorkflowRun.ArtifactID != id || d.WorkflowRun.WorkflowRunID == "" || d.WorkflowRun.WorkflowRunID != p.Generated.WorkflowRunID {
		return nil, reviewUncertain()
	}
	return out, nil
}
func (c *Client) ContributeDesignReview(ctx context.Context, project, id, run string, origin agent.Origin, input ReviewContributionInput, options ArtifactMutationOptions) (*ArtifactMutation[storage.ArtifactContribution], error) {
	path, project, err := reviewPath(project, id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(run) == "" {
		return nil, fmt.Errorf("workflow run is required")
	}
	path += "/rounds/" + url.PathEscape(run) + "/contributions"
	out, err := reviewWrite[storage.ArtifactContribution](ctx, c, project, path, origin, "contribution.write", input, options)
	if err != nil {
		return nil, err
	}
	d, p := out.Data, out.Provenance
	if d.ArtifactID != id || d.ContributionID == "" || d.ContributionID != p.Generated.ContributionID ||
		d.WorkflowRunID == nil || *d.WorkflowRunID != run || p.Generated.WorkflowRunID != run {
		return nil, reviewUncertain()
	}
	return out, nil
}
func (c *Client) SynthesizeDesignReview(ctx context.Context, project, id, run string, origin agent.Origin, input ReviewSynthesisInput, options ArtifactMutationOptions) (*ArtifactMutation[ReviewSynthesis], error) {
	path, project, err := reviewPath(project, id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(run) == "" {
		return nil, fmt.Errorf("workflow run is required")
	}
	path += "/rounds/" + url.PathEscape(run) + "/synthesis"
	out, err := reviewWrite[ReviewSynthesis](ctx, c, project, path, origin, "contribution.write artifact_version.create artifact.write", input, options)
	if err != nil {
		return nil, err
	}
	d, p := out.Data, out.Provenance
	if d.Artifact == nil || d.Artifact.ArtifactID != id || d.Artifact.ProjectIdent != project ||
		d.Contribution == nil || d.Contribution.ArtifactID != id || d.Contribution.ContributionID == "" || d.Contribution.ContributionID != p.Generated.ContributionID ||
		d.Contribution.WorkflowRunID == nil || *d.Contribution.WorkflowRunID != run || p.Generated.WorkflowRunID != run ||
		(d.Version != nil && (d.Version.ArtifactID != id || p.Generated.ArtifactVersionID == nil || *p.Generated.ArtifactVersionID != d.Version.ArtifactVersionID)) ||
		(d.Version == nil && p.Generated.ArtifactVersionID != nil) {
		return nil, reviewUncertain()
	}
	return out, nil
}
func (c *Client) SetDesignReviewState(ctx context.Context, project, id string, origin agent.Origin, input ReviewStateInput, options ArtifactMutationOptions) (*ArtifactMutation[ReviewState], error) {
	path, project, err := reviewPath(project, id)
	if err != nil {
		return nil, err
	}
	out, err := reviewWrite[ReviewState](ctx, c, project, path+"/state", origin, "artifact.write contribution.write", input, options)
	if err != nil {
		return nil, err
	}
	d, p := out.Data, out.Provenance
	if d.Artifact == nil || d.Artifact.ArtifactID != id || d.Artifact.ProjectIdent != project || p.Generated.ArtifactID != id ||
		d.Contribution == nil || d.Contribution.ArtifactID != id || d.Contribution.ContributionID == "" || d.Contribution.ContributionID != p.Generated.ContributionID {
		return nil, reviewUncertain()
	}
	return out, nil
}
func (c *Client) DesignReviewContributions(ctx context.Context, project, id string, origin agent.Origin, filter storage.DesignReviewContributionFilter) (*ArtifactRead[[]storage.ArtifactContribution], error) {
	path, project, err := reviewPath(project, id)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	for key, value := range map[string]string{"round_id": filter.RoundID, "phase": filter.Phase, "role": filter.Role, "reviewed_version_id": filter.ReviewedVersionID, "read_set_contains": filter.ReadSetContains} {
		if strings.TrimSpace(value) != "" {
			q.Set(key, value)
		}
	}
	path += "/contributions"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out ArtifactRead[[]storage.ArtifactContribution]
	if err = c.artifactRead(ctx, project, path, origin, &out); err != nil {
		return nil, err
	}
	if out.Data == nil {
		return nil, fmt.Errorf("invalid review contributions response")
	}
	for _, v := range out.Data {
		if v.ArtifactID != id || v.ContributionID == "" {
			return nil, fmt.Errorf("invalid review contributions response")
		}
	}
	return &out, nil
}
