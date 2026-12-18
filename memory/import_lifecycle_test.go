package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
)

func TestImportedLifecycleSearchProjection(t *testing.T) {
	for _, tc := range []struct {
		name, replacement             string
		superseded, deprecated, stale bool
	}{
		{name: "active"},
		{name: "superseded", replacement: `"superseded_by":"next"`, superseded: true},
		{name: "empty supersession", replacement: `"superseded_by":""`, superseded: true},
		{name: "deprecated", replacement: `"status":"deprecated"`, deprecated: true},
		{name: "stale", replacement: `"stale_after":"2020-01-01T00:00:00Z"`, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := searchFixtureStore(t)
			item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
			switch {
			case tc.superseded:
				item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"superseded_by":null`, tc.replacement, 1)
			case tc.deprecated:
				item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"status":"stable"`, tc.replacement, 1)
			case tc.stale:
				item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"stale_after":null`, tc.replacement, 1)
			}
			sum := sha256.Sum256([]byte(item.SnapshotJSON))
			item.SemanticHash = fmt.Sprintf("%x", sum)
			response, err := ImportCurrent(t.Context(), store, "alpha", ImportCurrentRequest{SourceNamespace: "source", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
			if err != nil || response.Results[0].Action != "created" {
				t.Fatalf("import: %+v %v", response, err)
			}
			var record storage.GatewayMemory
			err = store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
				var e error
				record, _, e = tx.Memory(t.Context(), "alpha", item.LegacyID)
				return e
			})
			if err != nil {
				t.Fatal(err)
			}
			_, state, err := projectSearchRecord(record, time.Now())
			if err != nil || state.Superseded != tc.superseded || state.Deprecated != tc.deprecated || state.Stale != tc.stale {
				t.Fatalf("projection %+v %v", state, err)
			}
			projects, err := Projects(t.Context(), store)
			if err != nil {
				t.Fatal(err)
			}
			listed, err := Search(t.Context(), store, "alpha", SearchFilters{})
			if err != nil || len(listed.Memories) != 1 {
				t.Fatalf("stored records %+v %v", listed, err)
			}
			for _, project := range projects.Projects {
				if want := int64(1); project.ProjectIdent == "alpha" {
					if tc.superseded {
						want = 0
					}
					if project.MemoryCount != want {
						t.Fatalf("project count %d, want %d", project.MemoryCount, want)
					}
				}
			}
			if tc.superseded {
				if _, err := rebuildSearchWithModel(t.Context(), store, "alpha", &searchFixtureModel{}); err != nil {
					t.Fatal(err)
				}
				result, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest(item.Content), &searchFixtureModel{})
				if err != nil || len(result.Results) != 0 {
					t.Fatalf("superseded retrieved: %+v %v", result, err)
				}
				record.ServerRevision++
				if got, err := importedSuperseded(record); err != nil || got {
					t.Fatalf("stale stamp applied %v %v", got, err)
				}
				record.ServerRevision--
				different := strings.Repeat("b", 64)
				record.ConceptHash = &different
				if got, err := importedSuperseded(record); err != nil || got {
					t.Fatalf("different snapshot applied %v %v", got, err)
				}
			}
		})
	}
}

func TestPlainImportedSupersessionAndConflictingSources(t *testing.T) {
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON, item.SemanticHash, item.SourceRevision = "", "", 0
	item.SourceMetadata = json.RawMessage(`{"superseded_by":""}`)
	req := ImportCurrentRequest{SourceNamespace: "one", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
	r, err := ImportCurrent(t.Context(), store, "alpha", req)
	if err != nil || r.Results[0].Action != "created" {
		t.Fatalf("import %+v %v", r, err)
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		record, _, err := tx.Memory(t.Context(), "alpha", item.LegacyID)
		if err != nil {
			return err
		}
		got, err := importedSuperseded(record)
		if err != nil || !got {
			return fmt.Errorf("lost plain supersession %v %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	req.SourceNamespace = "two"
	req.Memories[0].GatewayID = r.Results[0].GatewayID
	req.Memories[0].BaseRevision = r.Results[0].ServerRevision
	req.Memories[0].SourceMetadata = json.RawMessage(`{"superseded_by":null}`)
	r, err = ImportCurrent(t.Context(), store, "alpha", req)
	if err != nil || r.Results[0].Action != "conflict" {
		t.Fatalf("conflicting lifecycle %+v %v", r, err)
	}
}

func TestImportedLifecycleIgnoresUnrecognizedCurrentMarker(t *testing.T) {
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON, item.SemanticHash, item.SourceRevision = "", "", 0
	item.SourceMetadata = json.RawMessage(`{"superseded_by":"replacement"}`)
	result, err := ImportCurrent(t.Context(), store, "alpha", ImportCurrentRequest{SourceNamespace: "source", SourceSHA256: strings.Repeat("c", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || result.Results[0].Action != "created" {
		t.Fatalf("import: %+v %v", result, err)
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		record, found, err := tx.Memory(t.Context(), "alpha", item.LegacyID)
		if err != nil || !found {
			return fmt.Errorf("record found=%v err=%v", found, err)
		}
		var root map[string]json.RawMessage
		if err := json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root); err != nil {
			return err
		}
		root[currentSnapshotKey] = json.RawMessage(`{"kind":"application-private-value","value":7}`)
		provenance, err := json.Marshal(root)
		if err != nil {
			return err
		}
		record.Provenance = json.RawMessage(provenance)
		if err := tx.UpdateMemory(t.Context(), record); err != nil {
			return err
		}
		got, err := importedSuperseded(record)
		if err != nil || !got {
			return fmt.Errorf("opaque marker displaced source lifecycle: superseded=%v err=%v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type storeLookupTransport struct{ store *storage.Store }

func (f *storeLookupTransport) PullMemories(ctx context.Context, project string, request PullRequest) (*PullResponse, error) {
	return Pull(ctx, f.store, project, request)
}

func (f *storeLookupTransport) MemoryProjects(ctx context.Context) (*ProjectsResponse, error) {
	return Projects(ctx, f.store)
}

func (f *storeLookupTransport) GetMemory(ctx context.Context, project, id string) (storage.GatewayMemory, error) {
	return ReadCurrent(ctx, f.store, project, id)
}

func (f *storeLookupTransport) PushMemoriesWithSource(context.Context, string, PushSource, []PushItem) (*PushResponse, error) {
	return nil, errors.New("lookup must not write")
}

func TestLookupResolvesProjectWithOnlySupersededImports(t *testing.T) {
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"superseded_by":null`, `"superseded_by":"next"`, 1)
	item.SemanticHash = fmt.Sprintf("%x", sha256.Sum256([]byte(item.SnapshotJSON)))
	if _, err := ImportCurrent(t.Context(), store, "alpha", ImportCurrentRequest{SourceNamespace: "source", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}); err != nil {
		t.Fatal(err)
	}
	gateway := &storeLookupTransport{store: store}
	projects, err := gateway.MemoryProjects(t.Context())
	if err != nil || len(projects.Projects) != 1 || projects.Projects[0].MemoryCount != 0 {
		t.Fatalf("projects %+v %v", projects, err)
	}
	for _, id := range []string{item.LegacyID, item.LegacyID[:8]} {
		got, err := GetCurrentIDs(t.Context(), gateway, []string{id})
		if err != nil || got[0].Memory == nil || got[0].Memory.ID != item.LegacyID || got[0].Memory.ProjectIdent != "alpha" {
			t.Fatalf("lookup %q: %+v %v", id, got, err)
		}
	}
}
