package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

type ArtifactChunkStatus struct {
	Status     string   `json:"status"`
	Current    int      `json:"current_chunk_count"`
	Stale      int      `json:"stale_chunk_count"`
	Superseded int      `json:"superseded_chunk_count"`
	Failed     []string `json:"failed_addresses"`
}
type ArtifactVersion struct {
	storage.ArtifactVersion
	ChunkingStatus ArtifactChunkStatus `json:"chunking_status"`
}
type ArtifactDetail struct {
	Artifact        storage.Artifact `json:"artifact"`
	CurrentVersion  *ArtifactVersion `json:"current_version"`
	AcceptedVersion *ArtifactVersion `json:"accepted_version"`
}
type ArtifactDiff struct {
	From           *string             `json:"from_version_id"`
	To             string              `json:"to_version_id"`
	Format         string              `json:"format"`
	ByteDelta      int                 `json:"byte_delta"`
	Diff           string              `json:"diff"`
	ChunkingStatus ArtifactChunkStatus `json:"chunking_status"`
}
type ArtifactRead[T any] struct {
	Data           T                   `json:"data"`
	ChunkingStatus ArtifactChunkStatus `json:"chunking_status"`
	Raw            json.RawMessage     `json:"-"`
}

func (out *ArtifactRead[T]) UnmarshalJSON(raw []byte) error {
	type wire ArtifactRead[T]
	var value wire
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	*out = ArtifactRead[T](value)
	out.Raw = append(json.RawMessage(nil), raw...)
	return nil
}

type ArtifactMutationProvenance struct {
	Actor struct {
		ActorID     string  `json:"actor_id"`
		ActorType   string  `json:"actor_type"`
		AgentSystem *string `json:"agent_system"`
		AgentID     *string `json:"agent_id"`
		Host        *string `json:"host"`
		DisplayName string  `json:"display_name"`
	} `json:"actor"`
	WorkflowRunID  *string `json:"workflow_run_id"`
	IdempotencyKey string  `json:"idempotency_key"`
	RequestID      string  `json:"request_id"`
	CreatedAt      int64   `json:"created_at"`
	Authorization  struct {
		Boundary       string   `json:"boundary"`
		RequiredScopes []string `json:"required_scopes"`
	} `json:"authorization"`
	Generated struct {
		CommentID         string  `json:"comment_id"`
		ArtifactID        string  `json:"artifact_id"`
		ArtifactVersionID *string `json:"artifact_version_id"`
		WorkflowRunID     string  `json:"workflow_run_id"`
		ContributionID    string  `json:"contribution_id"`
	} `json:"generated_resources"`
	Replay   *bool    `json:"replay"`
	Warnings []string `json:"warnings"`
}
type ArtifactCommentMutation struct {
	Data       storage.ArtifactComment    `json:"data"`
	Provenance ArtifactMutationProvenance `json:"provenance"`
}
type ArtifactMutation[T any] struct {
	Data       T                          `json:"data"`
	Provenance ArtifactMutationProvenance `json:"provenance"`
	Raw        json.RawMessage            `json:"-"`
}

func (out *ArtifactMutation[T]) UnmarshalJSON(raw []byte) error {
	type wire ArtifactMutation[T]
	var value wire
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	*out = ArtifactMutation[T](value)
	out.Raw = append(json.RawMessage(nil), raw...)
	return nil
}

type ArtifactCommentInput struct {
	TargetKind       string  `json:"target_kind"`
	TargetID         string  `json:"target_id"`
	ChildAddress     *string `json:"child_address,omitempty"`
	ParentCommentID  *string `json:"parent_comment_id,omitempty"`
	Body             string  `json:"body"`
	ActorDisplayName *string `json:"actor_display_name,omitempty"`
}
type ArtifactCommentNote struct {
	Note             *string
	ActorDisplayName *string
}
type ArtifactMutationOptions struct {
	IdempotencyKey string
	WorkflowRunID  string
}

func artifactPath(project string, ids ...string) (string, string, error) {
	project = projectid.NormalizeIdent(project)
	if project == "" {
		return "", "", fmt.Errorf("project is required")
	}
	path := "/v1/projects/" + url.PathEscape(project) + "/artifacts"
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return "", "", fmt.Errorf("artifact identifier is required")
		}
		path += "/" + url.PathEscape(id)
	}
	return path, project, nil
}
func artifactHeaders(project string, origin agent.Origin, scope string) (*agent.Origin, http.Header, error) {
	actor, err := agent.NormalizeOrigin(&origin)
	if err != nil {
		return nil, nil, err
	}
	h := http.Header{}
	h.Set("X-Agent-Project", project)
	h.Set("X-Agent-Scopes", scope)
	h.Set("X-Agent-Id", actor.SessionID)
	return actor, h, nil
}
func (c *Client) artifactRead(ctx context.Context, project, path string, origin agent.Origin, out any) error {
	actor, h, err := artifactHeaders(project, origin, "artifact.read")
	if err != nil {
		return err
	}
	return c.doTaskGoalLimitWithHeaders(ctx, http.MethodGet, path, nil, actor, nil, out, 5<<20, h)
}

func artifactMutationHeaders(project string, origin agent.Origin, scope string, options ArtifactMutationOptions) (*agent.Origin, http.Header, string, string, error) {
	actor, h, err := artifactHeaders(project, origin, scope)
	if err != nil {
		return nil, nil, "", "", err
	}
	system := actor.Provider
	if system == "antigravity" {
		system = "other"
	}
	key := strings.TrimSpace(options.IdempotencyKey)
	if key == "" {
		key = uuid.NewString()
	}
	if len(key) > 255 {
		return nil, nil, "", "", fmt.Errorf("idempotency key too long")
	}
	h.Set("Idempotency-Key", key)
	h.Set("X-Actor-Type", "agent")
	h.Set("X-Agent-System", system)
	if _, host := agent.MachineMetadata(); host != nil {
		h.Set("X-Host", *host)
	}
	if options.WorkflowRunID != "" {
		h.Set("X-Workflow-Run-ID", options.WorkflowRunID)
	}
	return actor, h, key, system, nil
}

func validArtifactProvenance(p ArtifactMutationProvenance, actor *agent.Origin, key, system string) bool {
	return p.IdempotencyKey == key && p.Replay != nil && p.RequestID != "" && p.Actor.ActorID != "" && p.Actor.ActorType == "agent" && p.Actor.AgentID != nil && *p.Actor.AgentID == actor.SessionID && p.Actor.AgentSystem != nil && *p.Actor.AgentSystem == system
}
func (c *Client) ListArtifacts(ctx context.Context, project string, origin agent.Origin, filter storage.ArtifactFilters) (*ArtifactRead[[]storage.Artifact], error) {
	path, project, err := artifactPath(project)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	for k, v := range map[string]string{"kind": filter.Kind, "subkind": filter.Subkind, "lifecycle_state": filter.LifecycleState, "label": filter.Label, "actor_id": filter.ActorID, "q": filter.Query} {
		if strings.TrimSpace(v) != "" {
			q.Set(k, v)
		}
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out ArtifactRead[[]storage.Artifact]
	if err = c.artifactRead(ctx, project, path, origin, &out); err != nil {
		return nil, err
	}
	if out.Data == nil {
		return nil, fmt.Errorf("invalid artifact list response")
	}
	for _, a := range out.Data {
		if a.ProjectIdent != project || a.ArtifactID == "" {
			return nil, fmt.Errorf("invalid artifact list response")
		}
	}
	return &out, nil
}
func (c *Client) GetArtifact(ctx context.Context, project, id string, origin agent.Origin) (*ArtifactRead[ArtifactDetail], error) {
	path, project, err := artifactPath(project, id)
	if err != nil {
		return nil, err
	}
	var out ArtifactRead[ArtifactDetail]
	if err = c.artifactRead(ctx, project, path, origin, &out); err != nil {
		return nil, err
	}
	if out.Data.Artifact.ProjectIdent != project || out.Data.Artifact.ArtifactID != id {
		return nil, fmt.Errorf("invalid artifact detail response")
	}
	for _, v := range []*ArtifactVersion{out.Data.CurrentVersion, out.Data.AcceptedVersion} {
		if v != nil && v.ArtifactID != id {
			return nil, fmt.Errorf("invalid artifact version response")
		}
	}
	return &out, nil
}
func (c *Client) ArtifactVersions(ctx context.Context, project, id string, origin agent.Origin) (*ArtifactRead[[]ArtifactVersion], error) {
	path, project, err := artifactPath(project, id)
	if err != nil {
		return nil, err
	}
	var out ArtifactRead[[]ArtifactVersion]
	if err = c.artifactRead(ctx, project, path+"/versions", origin, &out); err != nil {
		return nil, err
	}
	if out.Data == nil {
		return nil, fmt.Errorf("invalid artifact versions response")
	}
	for _, v := range out.Data {
		if v.ArtifactID != id || v.ArtifactVersionID == "" {
			return nil, fmt.Errorf("invalid artifact version response")
		}
	}
	return &out, nil
}
func (c *Client) DiffArtifact(ctx context.Context, project, id, from, to string, origin agent.Origin) (*ArtifactRead[ArtifactDiff], error) {
	path, project, err := artifactPath(project, id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(from) == "" || strings.TrimSpace(to) == "" {
		return nil, fmt.Errorf("version identifiers are required")
	}
	path += "/versions/" + url.PathEscape(to) + "/diff?" + url.Values{"base_version_id": []string{from}}.Encode()
	var out ArtifactRead[ArtifactDiff]
	if err = c.artifactRead(ctx, project, path, origin, &out); err != nil {
		return nil, err
	}
	if out.Data.From == nil || *out.Data.From != from || out.Data.To != to {
		return nil, fmt.Errorf("invalid artifact diff response")
	}
	return &out, nil
}
func (c *Client) ArtifactComments(ctx context.Context, project, id string, origin agent.Origin) (*ArtifactRead[[]storage.ArtifactComment], error) {
	path, project, err := artifactPath(project, id)
	if err != nil {
		return nil, err
	}
	var out ArtifactRead[[]storage.ArtifactComment]
	if err = c.artifactRead(ctx, project, path+"/comments", origin, &out); err != nil {
		return nil, err
	}
	if out.Data == nil {
		return nil, fmt.Errorf("invalid artifact comments response")
	}
	for _, item := range out.Data {
		if item.ArtifactID != id || item.CommentID == "" {
			return nil, fmt.Errorf("invalid artifact comments response")
		}
	}
	return &out, nil
}
func (c *Client) AddArtifactComment(ctx context.Context, project, id string, origin agent.Origin, input ArtifactCommentInput, options ArtifactMutationOptions) (*ArtifactCommentMutation, error) {
	return c.artifactCommentWrite(ctx, project, id, "", "", origin, input, options)
}
func (c *Client) ResolveArtifactComment(ctx context.Context, project, id, comment string, origin agent.Origin, note ArtifactCommentNote, options ArtifactMutationOptions) (*ArtifactCommentMutation, error) {
	body := struct {
		Note  *string `json:"resolution_note,omitempty"`
		Actor *string `json:"actor_display_name,omitempty"`
	}{note.Note, note.ActorDisplayName}
	return c.artifactCommentWrite(ctx, project, id, comment, "resolve", origin, body, options)
}
func (c *Client) ReopenArtifactComment(ctx context.Context, project, id, comment string, origin agent.Origin, note ArtifactCommentNote, options ArtifactMutationOptions) (*ArtifactCommentMutation, error) {
	body := struct {
		Note  *string `json:"note_body,omitempty"`
		Actor *string `json:"actor_display_name,omitempty"`
	}{note.Note, note.ActorDisplayName}
	return c.artifactCommentWrite(ctx, project, id, comment, "reopen", origin, body, options)
}
func (c *Client) artifactCommentWrite(ctx context.Context, project, id, comment, op string, origin agent.Origin, body any, options ArtifactMutationOptions) (*ArtifactCommentMutation, error) {
	path, project, err := artifactPath(project, id)
	if err != nil {
		return nil, err
	}
	path += "/comments"
	if op != "" {
		if strings.TrimSpace(comment) == "" {
			return nil, fmt.Errorf("comment identifier is required")
		}
		path += "/" + url.PathEscape(comment) + "/" + op
	}
	scope := "comment.write"
	if op == "resolve" {
		scope = "comment.resolve"
	}
	actor, h, key, system, err := artifactMutationHeaders(project, origin, scope, options)
	if err != nil {
		return nil, err
	}
	var out ArtifactCommentMutation
	err = c.doTaskGoalLimitWithHeaders(ctx, http.MethodPost, path, body, actor, nil, &out, 5<<20, h)
	if err != nil {
		return nil, fmt.Errorf("artifact comment outcome not confirmed; inspect comments before retrying: %w", err)
	}
	p := out.Provenance
	if out.Data.ArtifactID != id || out.Data.CommentID == "" || (op != "" && out.Data.CommentID != comment) ||
		p.Generated.CommentID != out.Data.CommentID || !validArtifactProvenance(p, actor, key, system) ||
		(op == "resolve" && out.Data.State != "resolved") || (op == "reopen" && out.Data.State != "open") {
		return nil, fmt.Errorf("artifact comment outcome uncertain; inspect comments before retrying")
	}
	return &out, nil
}
