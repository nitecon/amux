package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker"
)

var specMCPTools = []storage.TaskTool{
	{Name: "spec_import", Description: "Import a spec manifest from the bound checkout. Inspect the project before retrying an uncertain write.", InputSchema: json.RawMessage(`{"type":"object","properties":{"file":{"type":"string","minLength":1},"title":{"type":"string"},"labels":{"type":"array","items":{"type":"string"}},"body":{"type":"string"},"body_file":{"type":"string"},"source_doc":{"type":"string"},"source_artifact_id":{"type":"string"},"source_artifact_version_id":{"type":"string"},"idempotency_key":{"type":"string"},"workflow_run_id":{"type":"string"}},"required":["file"],"additionalProperties":false}`)},
	{Name: "spec_version", Description: "Create a spec version from the bound checkout. Inspect the spec before retrying an uncertain write.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"file":{"type":"string","minLength":1},"version_label":{"type":"string"},"parent_version_id":{"type":"string"},"body":{"type":"string"},"body_file":{"type":"string"},"source_doc":{"type":"string"},"idempotency_key":{"type":"string"},"workflow_run_id":{"type":"string"}},"required":["id","file"],"additionalProperties":false}`)},
	{Name: "spec_accept", Description: "Accept an existing spec version. Inspect the spec before retrying an uncertain write.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"version_id":{"type":"string","minLength":1},"idempotency_key":{"type":"string"},"workflow_run_id":{"type":"string"}},"required":["id","version_id"],"additionalProperties":false}`)},
	{Name: "spec_manifest", Description: "Read a spec manifest in the bound project.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"version_id":{"type":"string"}},"required":["id"],"additionalProperties":false}`)},
	{Name: "spec_manifest_item", Description: "Read a spec manifest item in the bound project.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"item_id":{"type":"string","minLength":1},"version_id":{"type":"string"}},"required":["id","item_id"],"additionalProperties":false}`)},
}

func isSpecMCP(name string) bool {
	for _, t := range specMCPTools {
		if t.Name == name {
			return true
		}
	}
	return false
}

type specMutationArgs struct {
	Key      string `json:"idempotency_key"`
	Workflow string `json:"workflow_run_id"`
}
type specSourceArgs struct {
	File      string  `json:"file"`
	Body      *string `json:"body"`
	BodyFile  *string `json:"body_file"`
	SourceDoc *string `json:"source_doc"`
	specMutationArgs
}
type specImportArgs struct {
	specSourceArgs
	Title                   *string  `json:"title"`
	Labels                  []string `json:"labels"`
	SourceArtifactID        *string  `json:"source_artifact_id"`
	SourceArtifactVersionID *string  `json:"source_artifact_version_id"`
}
type specVersionArgs struct {
	specSourceArgs
	ID              string  `json:"id"`
	VersionLabel    *string `json:"version_label"`
	ParentVersionID *string `json:"parent_version_id"`
}
type specAcceptArgs struct {
	specMutationArgs
	ID        string `json:"id"`
	VersionID string `json:"version_id"`
}
type specManifestArgs struct {
	ID        string `json:"id"`
	VersionID string `json:"version_id"`
}
type specManifestItemArgs struct {
	specManifestArgs
	ItemID string `json:"item_id"`
}

func callSpecMCP(ctx context.Context, c *gatewayclient.Client, b worker.HandoffBinding, name string, raw json.RawMessage) storage.ToolResult {
	var a struct {
		ID                      string   `json:"id"`
		File                    string   `json:"file"`
		Title                   *string  `json:"title"`
		Labels                  []string `json:"labels"`
		Body                    *string  `json:"body"`
		BodyFile                *string  `json:"body_file"`
		SourceDoc               *string  `json:"source_doc"`
		SourceArtifactID        *string  `json:"source_artifact_id"`
		SourceArtifactVersionID *string  `json:"source_artifact_version_id"`
		VersionLabel            *string  `json:"version_label"`
		ParentVersionID         *string  `json:"parent_version_id"`
		VersionID               string   `json:"version_id"`
		ItemID                  string   `json:"item_id"`
		Key                     string   `json:"idempotency_key"`
		Workflow                string   `json:"workflow_run_id"`
	}
	var target any
	switch name {
	case "spec_import":
		target = &specImportArgs{}
	case "spec_version":
		target = &specVersionArgs{}
	case "spec_accept":
		target = &specAcceptArgs{}
	case "spec_manifest":
		target = &specManifestArgs{}
	case "spec_manifest_item":
		target = &specManifestItemArgs{}
	default:
		return localGatewayToolResult(nil, fmt.Errorf("unknown spec tool"))
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return localGatewayToolResult(nil, fmt.Errorf("spec arguments must be an object"))
	}
	if err := decoder.Decode(target); err != nil {
		return localGatewayToolResult(nil, fmt.Errorf("invalid spec arguments: %w", err))
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return localGatewayToolResult(nil, fmt.Errorf("spec arguments require one object"))
	}
	switch v := target.(type) {
	case *specImportArgs:
		a.File, a.Body, a.BodyFile, a.SourceDoc = v.File, v.Body, v.BodyFile, v.SourceDoc
		a.Key, a.Workflow = v.Key, v.Workflow
		a.Title, a.Labels = v.Title, v.Labels
		a.SourceArtifactID, a.SourceArtifactVersionID = v.SourceArtifactID, v.SourceArtifactVersionID
	case *specVersionArgs:
		a.File, a.Body, a.BodyFile, a.SourceDoc = v.File, v.Body, v.BodyFile, v.SourceDoc
		a.Key, a.Workflow = v.Key, v.Workflow
		a.ID, a.VersionLabel, a.ParentVersionID = v.ID, v.VersionLabel, v.ParentVersionID
	case *specAcceptArgs:
		a.ID, a.VersionID, a.Key, a.Workflow = v.ID, v.VersionID, v.Key, v.Workflow
	case *specManifestArgs:
		a.ID, a.VersionID = v.ID, v.VersionID
	case *specManifestItemArgs:
		a.ID, a.VersionID, a.ItemID = v.ID, v.VersionID, v.ItemID
	}
	opts := gatewayclient.ArtifactMutationOptions{IdempotencyKey: a.Key, WorkflowRunID: a.Workflow}
	var out any
	var err error
	switch name {
	case "spec_import", "spec_version":
		if strings.TrimSpace(a.File) == "" || (name == "spec_version" && strings.TrimSpace(a.ID) == "") {
			return localGatewayToolResult(nil, fmt.Errorf("spec file and identifier are required"))
		}
		var source *tools.SpecSource
		source, err = tools.PrepareSpecSource(ctx, b.Directory, a.File, tools.SpecSourceOptions{Title: a.Title, SourceDoc: a.SourceDoc, Body: a.Body, BodyFile: a.BodyFile})
		if err != nil {
			break
		}
		if name == "spec_import" {
			if err = tools.ValidateSpecTitle(source.Title); err != nil {
				break
			}
			out, err = c.ImportSpec(ctx, b.Project, b.Owner, gatewayclient.SpecImportInput{Title: source.Title, Labels: a.Labels, Body: &source.Body, Manifest: source.Manifest, FileBodies: source.FileBodies, SourceDoc: source.SourceDoc, SourceArtifactID: a.SourceArtifactID, SourceArtifactVersionID: a.SourceArtifactVersionID}, opts)
		} else {
			out, err = c.VersionSpec(ctx, b.Project, a.ID, b.Owner, gatewayclient.SpecVersionInput{VersionLabel: a.VersionLabel, ParentVersionID: a.ParentVersionID, Body: &source.Body, Manifest: source.Manifest, FileBodies: source.FileBodies, SourceDoc: source.SourceDoc}, opts)
		}
	case "spec_accept":
		out, err = c.AcceptSpec(ctx, b.Project, a.ID, b.Owner, gatewayclient.SpecAcceptInput{VersionID: a.VersionID}, opts)
	case "spec_manifest":
		out, err = c.GetSpecManifest(ctx, b.Project, a.ID, a.VersionID, b.Owner)
	case "spec_manifest_item":
		if strings.TrimSpace(a.ItemID) == "" {
			return localGatewayToolResult(nil, fmt.Errorf("manifest item identifier is required"))
		}
		out, err = c.GetSpecManifestItem(ctx, b.Project, a.ID, a.ItemID, a.VersionID, b.Owner)
	default:
		return localGatewayToolResult(nil, fmt.Errorf("unknown spec tool"))
	}
	if err != nil {
		return localGatewayToolResult(nil, err)
	}
	return localGatewayToolResult(json.Marshal(out))
}
