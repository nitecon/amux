package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

type SpecImportInput struct {
	Title                   string            `json:"title"`
	Labels                  []string          `json:"labels,omitempty"`
	Body                    *string           `json:"body,omitempty"`
	Manifest                json.RawMessage   `json:"manifest"`
	FileBodies              map[string]string `json:"file_bodies,omitempty"`
	SourceDoc               *string           `json:"source_doc,omitempty"`
	SourceArtifactID        *string           `json:"source_artifact_id,omitempty"`
	SourceArtifactVersionID *string           `json:"source_artifact_version_id,omitempty"`
	ActorDisplayName        *string           `json:"actor_display_name,omitempty"`
}
type SpecVersionInput struct {
	VersionLabel     *string           `json:"version_label,omitempty"`
	ParentVersionID  *string           `json:"parent_version_id,omitempty"`
	Body             *string           `json:"body,omitempty"`
	Manifest         json.RawMessage   `json:"manifest"`
	FileBodies       map[string]string `json:"file_bodies,omitempty"`
	SourceDoc        *string           `json:"source_doc,omitempty"`
	ActorDisplayName *string           `json:"actor_display_name,omitempty"`
}
type SpecAcceptInput struct {
	VersionID        string  `json:"version_id"`
	ActorDisplayName *string `json:"actor_display_name,omitempty"`
}
type SpecImportData struct {
	Artifact storage.Artifact        `json:"artifact"`
	Version  storage.ArtifactVersion `json:"version"`
}
type SpecManifest struct {
	ArtifactID        string             `json:"artifact_id"`
	ArtifactVersionID string             `json:"artifact_version_id"`
	Manifest          json.RawMessage    `json:"manifest"`
	Items             []SpecManifestItem `json:"items"`
	StabilityPolicy   json.RawMessage    `json:"stability_policy"`
}
type SpecManifestItem struct {
	ManifestItemID     string          `json:"manifest_item_id"`
	Phase              *string         `json:"phase"`
	TaskCode           *string         `json:"task_code"`
	Team               *string         `json:"team"`
	Title              string          `json:"title"`
	Status             *string         `json:"status"`
	Dependencies       []string        `json:"dependencies"`
	Labels             []string        `json:"labels"`
	TouchSurface       []string        `json:"touch_surface"`
	AcceptanceCriteria []string        `json:"acceptance_criteria"`
	ValidationPlan     []string        `json:"validation_plan"`
	GatewayTaskID      *string         `json:"gateway_task_id"`
	SpecFile           *string         `json:"spec_file"`
	SpecBody           *string         `json:"spec_body"`
	Metadata           json.RawMessage `json:"metadata"`
}

func specPath(project string, ids ...string) (string, string, error) {
	path, project, err := artifactPath(project)
	if err != nil {
		return "", "", err
	}
	path = strings.TrimSuffix(path, "/artifacts") + "/specs"
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return "", "", fmt.Errorf("spec identifier is required")
		}
		path += "/" + url.PathEscape(id)
	}
	return path, project, nil
}
func specWrite[T any](ctx context.Context, c *Client, project, path, scope string, origin agent.Origin, input any, opts ArtifactMutationOptions) (*ArtifactMutation[T], error) {
	actor, headers, key, system, err := artifactMutationHeaders(project, origin, scope, opts)
	if err != nil {
		return nil, err
	}
	var out ArtifactMutation[T]
	if err = c.doTaskGoalLimitWithHeaders(ctx, http.MethodPost, path, input, actor, nil, &out, 5<<20, headers); err != nil {
		return nil, fmt.Errorf("spec write outcome not confirmed; inspect the spec before retrying: %w", err)
	}
	if !validArtifactProvenance(out.Provenance, actor, key, system) {
		return nil, fmt.Errorf("spec write outcome uncertain; inspect the spec before retrying")
	}
	return &out, nil
}
func (c *Client) ImportSpec(ctx context.Context, project string, origin agent.Origin, input SpecImportInput, opts ArtifactMutationOptions) (*ArtifactMutation[SpecImportData], error) {
	path, project, err := specPath(project)
	if err != nil {
		return nil, err
	}
	out, err := specWrite[SpecImportData](ctx, c, project, path, "artifact.write artifact_version.create", origin, input, opts)
	if err != nil {
		return nil, err
	}
	a, v := out.Data.Artifact, out.Data.Version
	p := out.Provenance
	if a.ProjectIdent != project || a.Kind != "spec" || a.ArtifactID == "" ||
		v.ArtifactID != a.ArtifactID || v.ArtifactVersionID == "" ||
		p.Generated.ArtifactID != a.ArtifactID || p.Generated.ArtifactVersionID == nil ||
		*p.Generated.ArtifactVersionID != v.ArtifactVersionID {
		return nil, fmt.Errorf("spec import outcome uncertain; inspect the project before retrying")
	}
	return out, nil
}
func (c *Client) VersionSpec(ctx context.Context, project, id string, origin agent.Origin, input SpecVersionInput, opts ArtifactMutationOptions) (*ArtifactMutation[storage.ArtifactVersion], error) {
	path, project, err := specPath(project, id, "versions")
	if err != nil {
		return nil, err
	}
	out, err := specWrite[storage.ArtifactVersion](ctx, c, project, path, "artifact_version.create", origin, input, opts)
	if err != nil {
		return nil, err
	}
	v, p := out.Data, out.Provenance
	if v.ArtifactID != id || v.ArtifactVersionID == "" ||
		p.Generated.ArtifactVersionID == nil || *p.Generated.ArtifactVersionID != v.ArtifactVersionID {
		return nil, fmt.Errorf("spec version outcome uncertain; inspect the spec before retrying")
	}
	return out, nil
}
func (c *Client) AcceptSpec(ctx context.Context, project, id string, origin agent.Origin, input SpecAcceptInput, opts ArtifactMutationOptions) (*ArtifactMutation[storage.ArtifactContribution], error) {
	version := input.VersionID
	if strings.TrimSpace(version) == "" {
		return nil, fmt.Errorf("version identifier is required")
	}
	path, project, err := specPath(project, id, "accept")
	if err != nil {
		return nil, err
	}
	out, err := specWrite[storage.ArtifactContribution](ctx, c, project, path, "artifact_version.accept artifact.write", origin, input, opts)
	if err != nil {
		return nil, err
	}
	d, p := out.Data, out.Provenance
	if d.ArtifactID != id || d.TargetID != version || d.ContributionID == "" ||
		p.Generated.ContributionID != d.ContributionID || p.Generated.ArtifactVersionID == nil ||
		*p.Generated.ArtifactVersionID != version {
		return nil, fmt.Errorf("spec acceptance outcome uncertain; inspect the spec before retrying")
	}
	return out, nil
}
func (c *Client) GetSpecManifest(ctx context.Context, project, id, version string, origin agent.Origin) (*ArtifactRead[SpecManifest], error) {
	path, project, err := specPath(project, id, "manifest")
	if err != nil {
		return nil, err
	}
	if version != "" {
		path += "?" + url.Values{"version_id": []string{version}}.Encode()
	}
	var out ArtifactRead[SpecManifest]
	if err = c.artifactRead(ctx, project, path, origin, &out); err != nil {
		return nil, err
	}
	if out.Data.ArtifactID != id || out.Data.ArtifactVersionID == "" || (version != "" && out.Data.ArtifactVersionID != version) || out.Data.Items == nil {
		return nil, fmt.Errorf("invalid spec manifest response")
	}
	return &out, nil
}

func (c *Client) GetSpecManifestItem(ctx context.Context, project, id, item, version string, origin agent.Origin) (*ArtifactRead[SpecManifestItem], error) {
	path, project, err := specPath(project, id, "manifest", item)
	if err != nil {
		return nil, err
	}
	if version != "" {
		path += "?" + url.Values{"version_id": []string{version}}.Encode()
	}
	var out ArtifactRead[SpecManifestItem]
	if err = c.artifactRead(ctx, project, path, origin, &out); err != nil {
		return nil, err
	}
	if out.Data.ManifestItemID != item {
		return nil, fmt.Errorf("invalid spec manifest item response")
	}
	return &out, nil
}
