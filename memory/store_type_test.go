package memory

import "testing"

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
