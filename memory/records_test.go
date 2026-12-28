package memory

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type metadataStoreGateway struct{ *structuredFixtureTransport }

func (g *metadataStoreGateway) CreateMemoryOKF(ctx context.Context, project string, request OKFCreateRequest) (*OKFCreateResult, error) {
	return CreateOrBootstrapOKF(ctx, g.store, project, request)
}
func TestStoreSourceMetadataPreservesCurrentSnapshot(t *testing.T) {
	gateway := &metadataStoreGateway{&structuredFixtureTransport{store: searchFixtureStore(t)}}
	empty, whitespace, agent, file := "", "  ", "agent: Ω ", "../opaque file.md"
	for _, tc := range []struct {
		name        string
		agent, file *string
	}{{"absent", nil, nil}, {"empty", &empty, &empty}, {"whitespace", &whitespace, &whitespace}, {"opaque", &agent, &file}} {
		t.Run(tc.name, func(t *testing.T) {
			created, err := StoreCurrent(t.Context(), gateway, "alpha", StoreRequest{Content: "fixture " + tc.name, Agent: tc.agent, SourceFile: tc.file})
			if err != nil || created.GatewayMemoryID == nil {
				t.Fatalf("store=%+v err=%v", created, err)
			}
			verify := func() {
				t.Helper()
				record, err := CurrentRecord(t.Context(), gateway, "alpha", *created.GatewayMemoryID)
				if err != nil {
					t.Fatal(err)
				}
				if record.SourceAgentID != nil {
					t.Fatal("descriptive agent became authenticated source")
				}
				var root map[string]json.RawMessage
				var state currentSnapshot
				if err := json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(root[currentSnapshotKey], &state); err != nil {
					t.Fatal(err)
				}
				snapshot, err := verifiedCurrentSnapshot(record, "alpha", state)
				if err != nil {
					t.Fatal(err)
				}
				var gotAgent, gotFile, generated *string
				if err := json.Unmarshal(snapshot.Fields["agent"], &gotAgent); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(snapshot.Fields["source_file"], &gotFile); err != nil {
					t.Fatal(err)
				}
				var okf map[string]json.RawMessage
				if err := json.Unmarshal(snapshot.Fields["okf"], &okf); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(okf["generated_by"], &generated); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(gotAgent, tc.agent) || !reflect.DeepEqual(gotFile, tc.file) || !reflect.DeepEqual(generated, tc.agent) {
					t.Fatalf("agent=%v file=%v generated=%v", gotAgent, gotFile, generated)
				}
				doc, err := CurrentOKFDocument(t.Context(), gateway, "alpha", record.ID)
				if err != nil {
					t.Fatal(err)
				}
				if tc.agent != nil && strings.TrimSpace(*tc.agent) != "" {
					if !strings.Contains(doc, "generated:") {
						t.Fatalf("missing generated: %s", doc)
					}
				} else if strings.Contains(doc, "generated:") {
					t.Fatalf("invalid blank generated projection: %s", doc)
				}
				if tc.agent != nil {
					matched, err := FilterCurrentRecords(t.Context(), gateway, "alpha", CurrentFilter{Agent: tc.agent})
					if err != nil {
						t.Fatal(err)
					}
					found := false
					for _, r := range matched {
						found = found || r.ID == record.ID
					}
					if !found {
						t.Fatalf("agent filter missed %s", record.ID)
					}
				}
			}
			verify()
			changed := "updated " + tc.name
			if _, err := UpdateCurrent(t.Context(), gateway, "alpha", *created.GatewayMemoryID, &changed, nil, nil); err != nil {
				t.Fatal(err)
			}
			verify()
		})
	}
	invalid := string([]byte{0xff})
	if _, err := StoreCurrent(t.Context(), gateway, "alpha", StoreRequest{Content: "invalid", Agent: &invalid}); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}
	body, typ := "plain", "user"
	plain, err := Push(t.Context(), gateway.store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id, revision := *plain.Results[0].GatewayMemoryID, *plain.Results[0].ServerRevision
	_, err = CreateOrBootstrapOKF(t.Context(), gateway.store, "alpha", OKFCreateRequest{Document: "---\ntype: Guide\n---\nbody", GatewayMemoryID: id, BaseRevision: &revision, Agent: &agent})
	if !errors.Is(err, ErrOKFCreateRequest) {
		t.Fatalf("bootstrap accepted source override: %v", err)
	}
}

func TestBlankStoreAgentPreservesOtherGeneratedSnapshotFields(t *testing.T) {
	snapshot, err := ParseLegacySnapshot([]byte(pinnedLegacySnapshot), pinnedLegacyHash)
	if err != nil {
		t.Fatal(err)
	}
	var before map[string]json.RawMessage
	if err := json.Unmarshal(snapshot.Fields["okf"], &before); err != nil {
		t.Fatal(err)
	}
	agent := " "
	updated, err := applyStoreMetadata(snapshot, &agent, nil)
	if err != nil {
		t.Fatal(err)
	}
	var after map[string]json.RawMessage
	if err := json.Unmarshal(updated.Fields["okf"], &after); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"generated_at", "extensions"} {
		if string(after[key]) != string(before[key]) {
			t.Fatalf("%s changed: %s -> %s", key, before[key], after[key])
		}
	}
	envelope, err := LegacySnapshotEnvelope(updated, 1)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Document string `json:"document"`
	}
	if err := json.Unmarshal(envelope, &wire); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wire.Document, "generated:") {
		t.Fatalf("blank generated identity leaked into invalid projection: %s", wire.Document)
	}
}

func TestStoreCurrentConceptTypeFiltersRetrieval(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &okfImportFixtureTransport{structuredFixtureTransport: &structuredFixtureTransport{store: store}}
	ids := map[string]string{}
	for _, typ := range []string{"user", "reference"} {
		result, err := StoreCurrent(ctx, gateway, "alpha", StoreRequest{Content: "canine guidance " + typ, MemoryType: typ})
		if err != nil {
			t.Fatal(err)
		}
		ids[typ] = *result.GatewayMemoryID
		doc, err := CurrentOKFDocument(ctx, gateway, "alpha", ids[typ])
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := semanticParseConcept(doc)
		if err != nil {
			t.Fatal(err)
		}
		if parsed.fields["type"] != "Agent Memory/"+typ {
			t.Fatalf("type for %s: %v", typ, parsed.fields["type"])
		}
		meta, ok := parsed.fields["x-agent-memory"].(map[string]any)
		if !ok || meta["memory_type"] != typ {
			t.Fatalf("memory type for %s: %+v", typ, meta)
		}
	}
	model := &searchFixtureModel{}
	if _, err := rebuildSearchWithModel(ctx, store, "alpha", model); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"user", "reference"} {
		req := searchFixtureRequest("canine")
		req.ConceptType = "Agent Memory/" + typ
		result, err := hybridSearchWithModel(ctx, store, "alpha", req, model)
		if err != nil || len(result.Results) != 1 || result.Results[0].Memory.ID != ids[typ] {
			t.Fatalf("filter %s: %+v %v", typ, result, err)
		}
	}
}
