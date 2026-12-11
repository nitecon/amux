package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"gopkg.in/yaml.v3"
)

const (
	okfImportMaxFiles = 10000
	okfImportMaxBytes = 32 << 20
)

type OKFImportOptions struct {
	Root      string
	Source    string
	NewIDs    bool
	Apply     bool
	Baselines map[string]int64
}
type OKFImportItem struct {
	Path             string `json:"path"`
	SHA256           string `json:"sha256"`
	SourceID         string `json:"source_id,omitempty"`
	GatewayMemoryID  string `json:"gateway_memory_id,omitempty"`
	Action           string `json:"action"`
	SemanticRevision int64  `json:"semantic_revision,omitempty"`
	ServerRevision   int64  `json:"server_revision,omitempty"`
	Error            string `json:"error,omitempty"`
}
type OKFImportResult struct {
	ProjectIdent string          `json:"project_ident"`
	DryRun       bool            `json:"dry_run"`
	Items        []OKFImportItem `json:"items"`
}
type preparedOKFImport struct {
	item     OKFImportItem
	document []byte
	expected *int64
	plain    bool
	base     *int64
}

// ImportCurrentOKF previews by default and applies only after all files are
// captured and preflighted. A non-nil result is returned on a partial failure;
// new-ID writes are never retried automatically.
func ImportCurrentOKF(ctx context.Context, gateway OKFDocumentTransport, project string, options OKFImportOptions) (*OKFImportResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if gateway == nil || project == "" || project != projectid.NormalizeIdent(project) || options.Root == "" || options.Source == "" || !filepath.IsLocal(options.Source) {
		return nil, fmt.Errorf("invalid OKF import scope or source")
	}
	for _, part := range strings.FieldsFunc(options.Source, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return nil, fmt.Errorf("import source cannot contain parent components")
		}
	}
	mode, err := storage.InspectRegularPath(options.Root, options.Source)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	if mode.IsRegular() {
		paths = append(paths, options.Source)
	} else if mode.IsDir() {
		dir := filepath.Join(options.Source, "memories")
		names, e := storage.ListRegularDirectory(ctx, options.Root, dir, okfImportMaxFiles)
		if e != nil {
			return nil, e
		}
		for _, name := range names {
			if filepath.Ext(name) == ".md" {
				paths = append(paths, filepath.Join(dir, name))
			}
		}
	} else {
		return nil, fmt.Errorf("import source must be a file or directory")
	}
	sort.Strings(paths)
	if len(paths) > okfImportMaxFiles {
		return nil, fmt.Errorf("import exceeds file limit")
	}
	records, err := CurrentRecords(ctx, gateway, project)
	if err != nil {
		return nil, err
	}
	byID := map[string]storage.GatewayMemory{}
	for _, record := range records {
		byID[record.ID] = record
	}
	result := &OKFImportResult{ProjectIdent: project, DryRun: !options.Apply, Items: []OKFImportItem{}}
	prepared := make([]preparedOKFImport, 0, len(paths))
	seenIDs := map[string]bool{}
	totalBytes := 0
	for _, path := range paths {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		base := filepath.Base(path)
		if base == "index.md" || base == "log.md" {
			return result, fmt.Errorf("%s is not a memory document", base)
		}
		data, e := storage.ReadBoundedRegularFile(ctx, options.Root, path, okfCodecMaxDocumentBytes)
		if e != nil {
			return result, fmt.Errorf("read %s: %w", path, e)
		}
		totalBytes += len(data)
		if totalBytes > okfImportMaxBytes {
			return result, fmt.Errorf("import exceeds total byte limit")
		}
		if e = rejectOKFExportMarkers(string(data)); e != nil {
			return result, fmt.Errorf("import %s: %w", path, e)
		}
		concept, e := semanticParseConcept(string(data))
		if e != nil {
			return result, fmt.Errorf("parse %s: %w", path, e)
		}
		metadata, _ := concept.fields["x-agent-memory"].(map[string]any)
		scope := "project"
		if project == GlobalScopeIdent {
			scope = "global"
		}
		if value, ok := metadata["scope"].(string); ok && value != scope {
			return result, fmt.Errorf("%s: document scope differs", path)
		}
		if value, ok := metadata["project"].(string); ok && value != project {
			return result, fmt.Errorf("%s: document project differs", path)
		}
		sourceID, _ := metadata["id"].(string)
		if sourceID != "" {
			if seenIDs[sourceID] {
				return result, fmt.Errorf("duplicate document identity %s", sourceID)
			}
			seenIDs[sourceID] = true
		}
		sum := sha256.Sum256(data)
		entry := preparedOKFImport{item: OKFImportItem{Path: filepath.ToSlash(path), SHA256: fmt.Sprintf("%x", sum), SourceID: sourceID}, document: data}
		if options.NewIDs {
			entry.item.Action = "create"
			entry.document, e = stripOKFIdentity(concept)
			if e != nil {
				return result, fmt.Errorf("%s: %w", path, e)
			}
		} else {
			id := strings.TrimSuffix(base, filepath.Ext(base))
			if filepath.Ext(base) != ".md" || ValidateRecordID(id) != nil {
				return result, fmt.Errorf("%s: filename must be an exact gateway UUID", path)
			}
			record, found := byID[id]
			if !found {
				return result, fmt.Errorf("%s: %w", id, ErrRecordNotFound)
			}
			entry.item.GatewayMemoryID = id
			entry.item.ServerRevision = record.ServerRevision
			entry.item.Action = "update"
			if len(record.OKF) == 0 && record.ConceptHash == nil {
				if sourceID != "" && sourceID != id {
					return result, fmt.Errorf("%s: document identity differs", path)
				}
				if metadata != nil && metadata["revision"] != nil {
					return result, fmt.Errorf("%s: plain record has no semantic revision", path)
				}
				baseline, ok := options.Baselines[id]
				if !ok || baseline < 1 || baseline != record.ServerRevision {
					return result, fmt.Errorf("%s: missing or stale gateway baseline", path)
				}
				entry.plain = true
				entry.base = &baseline
			} else {
				var root map[string]json.RawMessage
				if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || root == nil {
					return result, ErrDocumentUpdateNeedsOKF
				}
				state, _, handled, e := currentSnapshotFromProvenance(record, project, root)
				if e != nil || !handled {
					return result, ErrDocumentUpdateNeedsOKF
				}
				if sourceID == "" || sourceID != state.SourceID {
					return result, fmt.Errorf("%s: document source identity differs", path)
				}
				revision, e := okfImportRevision(metadata["revision"])
				if e != nil || revision != state.SemanticRevision {
					return result, fmt.Errorf("%s: semantic revision is missing or stale", path)
				}
				entry.expected = &revision
			}
		}
		prepared = append(prepared, entry)
	}
	for i := range prepared {
		p := &prepared[i]
		if options.NewIDs || p.plain {
			request := OKFCreateRequest{Document: string(p.document), DryRun: true}
			if p.plain {
				request.GatewayMemoryID = p.item.GatewayMemoryID
				request.BaseRevision = p.base
			}
			if _, e := gateway.CreateMemoryOKF(ctx, project, request); e != nil {
				return result, fmt.Errorf("preflight %s: %w", p.item.Path, e)
			}
		} else {
			if _, e := putCurrentOKF(ctx, gateway, project, p.item.GatewayMemoryID, p.expected, &p.item.ServerRevision, bytes.NewReader(p.document), true); e != nil {
				return result, fmt.Errorf("preflight %s: %w", p.item.Path, e)
			}
		}
		result.Items = append(result.Items, p.item)
	}
	if !options.Apply {
		return result, nil
	}
	for i := range prepared {
		p := &prepared[i]
		item := &result.Items[i]
		if options.NewIDs || p.plain {
			request := OKFCreateRequest{Document: string(p.document)}
			if p.plain {
				request.GatewayMemoryID = p.item.GatewayMemoryID
				request.BaseRevision = p.base
			}
			receipt, e := gateway.CreateMemoryOKF(ctx, project, request)
			if e != nil {
				item.Action = "failed_or_uncertain"
				item.Error = e.Error()
				return result, fmt.Errorf("import %s: %w", p.item.Path, e)
			}
			if receipt == nil {
				item.Action = "failed_or_uncertain"
				return result, fmt.Errorf("import %s: missing receipt", p.item.Path)
			}
			item.GatewayMemoryID = receipt.GatewayMemoryID
			item.ServerRevision = receipt.ServerRevision
			item.SemanticRevision = receipt.SemanticRevision
			if receipt.Created {
				item.Action = "created"
			} else {
				item.Action = "updated"
			}
		} else {
			receipt, e := putCurrentOKF(ctx, gateway, project, p.item.GatewayMemoryID, p.expected, &p.item.ServerRevision, bytes.NewReader(p.document), false)
			if e != nil {
				item.Action = "failed_or_uncertain"
				item.Error = e.Error()
				return result, fmt.Errorf("import %s: %w", p.item.Path, e)
			}
			item.SemanticRevision = receipt.SemanticRevision
			item.ServerRevision = 0 // A no-op has no server write receipt.
			if receipt.Result != nil && receipt.Result.ServerRevision != nil {
				item.ServerRevision = *receipt.Result.ServerRevision
			}
			if receipt.Changed {
				item.Action = "updated"
			} else {
				item.Action = "unchanged"
			}
		}
	}
	return result, nil
}
func okfImportRevision(value any) (int64, error) {
	switch v := value.(type) {
	case int64:
		if v > 0 {
			return v, nil
		}
	case uint64:
		if v > 0 && v <= math.MaxInt64 {
			return int64(v), nil
		}
	}
	return 0, fmt.Errorf("invalid semantic revision")
}
func stripOKFIdentity(concept *semanticConcept) ([]byte, error) {
	expected := make(map[string]any, len(concept.fields))
	for key, value := range concept.fields {
		expected[key] = value
	}
	if metadata, ok := concept.fields["x-agent-memory"].(map[string]any); ok {
		copy := make(map[string]any, len(metadata))
		for key, value := range metadata {
			if key != "id" && key != "revision" {
				copy[key] = value
			}
		}
		expected["x-agent-memory"] = copy
	}
	root := concept.source.Metadata
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, _ := OKFString(root.Content[i])
		if key != "x-agent-memory" {
			continue
		}
		node := root.Content[i+1]
		if node.Kind == yaml.AliasNode {
			node = node.Alias
		}
		if node == nil || node.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("invalid identity metadata")
		}
		kept := make([]*yaml.Node, 0, len(node.Content))
		for j := 0; j+1 < len(node.Content); j += 2 {
			name, _ := OKFString(node.Content[j])
			if name != "id" && name != "revision" {
				kept = append(kept, node.Content[j], node.Content[j+1])
			}
		}
		node.Content = kept
	}
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(root); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	document := append([]byte("---\n"), buffer.Bytes()...)
	document = append(document, []byte("---\n"+concept.source.Body)...)
	parsed, err := semanticParseConcept(string(document))
	if err != nil {
		return nil, err
	}
	before, err := semanticJSON(expected)
	if err != nil {
		return nil, err
	}
	after, err := semanticJSON(parsed.fields)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(before, after) {
		return nil, fmt.Errorf("removing identity would alter document metadata")
	}
	return document, nil
}
