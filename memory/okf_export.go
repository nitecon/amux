package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

type OKFExportItem struct {
	GatewayMemoryID string `json:"gateway_memory_id"`
	ServerRevision  int64  `json:"server_revision"`
	DocumentID      string `json:"document_id,omitempty"`
	Path            string `json:"path"`
	ProjectedPlain  bool   `json:"projected_plain"`
}
type OKFExportResult struct {
	ProjectIdent string          `json:"project_ident"`
	Directory    string          `json:"directory"`
	DryRun       bool            `json:"dry_run"`
	Items        []OKFExportItem `json:"items"`
	Files        []string        `json:"files"`
}

// ExportCurrentOKF writes a current-only projection beneath an existing root.
// Plain records get an export-only document with no invented semantic revision;
// structured records retain their stored document and embedded source ID.
func ExportCurrentOKF(ctx context.Context, gateway RecordTransport, project, root, directory string, ids []string, dryRun bool) (*OKFExportResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if project == "" || project != projectid.NormalizeIdent(project) {
		return nil, fmt.Errorf("canonical gateway scope is required")
	}
	if root == "" || directory == "" || filepath.IsAbs(directory) || filepath.VolumeName(directory) != "" {
		return nil, fmt.Errorf("export directory must be relative to an existing root")
	}
	for _, component := range strings.FieldsFunc(directory, func(r rune) bool { return r == '/' || r == '\\' }) {
		if component == ".." {
			return nil, fmt.Errorf("export directory cannot escape its root")
		}
	}
	bundle, err := LoadOKFCurrentBundle(ctx, gateway, project)
	if err != nil {
		return nil, err
	}
	selected := make(map[string]*storage.GatewayMemory)
	if len(ids) == 0 {
		for i := range bundle.records {
			record := &bundle.records[i]
			superseded, err := importedSuperseded(*record)
			if err != nil {
				return nil, err
			}
			if superseded {
				continue
			}
			selected[record.ID] = record
		}
	} else {
		for _, id := range ids {
			record, e := bundle.resolve(id)
			if e != nil {
				return nil, e
			}
			selected[record.ID] = record
		}
	}
	names := make([]string, 0, len(selected))
	for id := range selected {
		names = append(names, id)
	}
	sort.Strings(names)
	result := &OKFExportResult{ProjectIdent: project, Directory: directory, DryRun: dryRun, Items: []OKFExportItem{}, Files: []string{}}
	files := make(map[string][]byte, len(names)+1)
	var index strings.Builder
	fmt.Fprintf(&index, "# Exported memory bundle\n\nBundle: `%s`\n\n", bundle.uri())
	for _, id := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		record := selected[id]
		item := OKFExportItem{GatewayMemoryID: id, ServerRevision: record.ServerRevision, Path: filepath.ToSlash(filepath.Join("memories", id+".md"))}
		var document string
		if len(record.OKF) == 0 && record.ConceptHash == nil {
			document, err = projectPlainOKF(*record)
			item.ProjectedPlain = true
			item.DocumentID = id
		} else {
			document, err = currentRecordOKFDocument(*record)
			if err == nil {
				var concept *semanticConcept
				concept, err = semanticParseConcept(document)
				if err == nil {
					metadata, _ := concept.fields["x-agent-memory"].(map[string]any)
					item.DocumentID, _ = metadata["id"].(string)
				}
			}
		}
		if err != nil {
			return nil, fmt.Errorf("export memory %s: %w", id, err)
		}
		if err = rejectOKFExportMarkers(document); err != nil {
			return nil, fmt.Errorf("export memory %s: %w", id, err)
		}
		files[filepath.FromSlash(item.Path)] = []byte(document)
		result.Items = append(result.Items, item)
		fmt.Fprintf(&index, "- [`%s`](memories/%s.md)\n", id, id)
	}
	if err = rejectOKFExportMarkers(index.String()); err != nil {
		return nil, err
	}
	files["index.md"] = []byte(index.String())
	for path := range files {
		result.Files = append(result.Files, filepath.ToSlash(path))
	}
	sort.Strings(result.Files)
	if dryRun {
		if err = storage.CheckNewFiles(ctx, root, directory, files); err != nil {
			return nil, err
		}
	} else if err = storage.WriteNewFiles(ctx, root, directory, files); err != nil {
		return nil, err
	}
	return result, nil
}

func projectPlainOKF(record storage.GatewayMemory) (string, error) {
	derived := deriveMemoryContent(record.Content)
	fields := map[string]any{"type": "Agent Memory/" + record.MemoryType, "tags": record.Tags, "status": "stable"}
	if derived.title != nil {
		fields["title"] = *derived.title
	}
	if derived.description != nil {
		fields["description"] = *derived.description
	}
	if len(derived.sources) > 0 {
		sources := []map[string]any{}
		for _, resource := range derived.sources {
			sources = append(sources, map[string]any{"id": derivedMemorySourceKey(resource), "resource": resource, "derived_by": "agent-memory/enrich@1"})
		}
		fields["sources"] = sources
	}
	frontmatter, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	scope := "project"
	ident := record.ProjectIdent
	if ident == GlobalScopeIdent {
		scope = "global"
		ident = ""
	}
	return renderNormalizedOKFDocument("---\n"+string(frontmatter)+"\n---\n"+record.Content, OKFRenderContext{ID: record.ID, MemoryType: record.MemoryType, Scope: scope, ProjectIdent: ident}, false)
}
func rejectOKFExportMarkers(text string) error {
	upper := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r - ('a' - 'A')
		}
		return r
	}, text)
	for _, marker := range []string{"-----BEGIN PRIVATE KEY-----", "-----BEGIN RSA PRIVATE KEY-----", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN=", "API_KEY=", "PASSWORD="} {
		if strings.Contains(upper, marker) {
			return fmt.Errorf("export blocked by secret marker %s", marker)
		}
	}
	return nil
}
