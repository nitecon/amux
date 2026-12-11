package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nitecon/amux/storage"
)

func importFixture(id string) ImportCurrentItem {
	raw := strings.ReplaceAll(pinnedLegacySnapshot, "a36b4afa-be55-4436-8449-a9bb94df2372", id)
	raw = strings.Replace(raw, `"body":"Fixture beta"`, "\"body\":\"<>&\u2028\"", 1)
	raw = " \n" + raw + "\n"
	sum := sha256.Sum256([]byte(raw))
	count := int64(7)
	return ImportCurrentItem{LegacyID: id, Content: "<>&\u2028", MemoryType: "user", Tags: []string{}, SourceMetadata: json.RawMessage(`{"large":9007199254740993}`), SnapshotJSON: raw, SemanticHash: fmt.Sprintf("%x", sum), SourceRevision: 1, AccessCount: &count}
}

func TestImportCurrentRetryIdentityAndAccess(t *testing.T) {
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	req := ImportCurrentRequest{SourceNamespace: "fixture-install", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := ImportCurrent(context.Background(), store, "alpha", req)
			if err == nil && (len(r.Results) != 1 || (r.Results[0].Action != "created" && r.Results[0].Action != "unchanged")) {
				err = fmt.Errorf("unexpected receipt: %+v", r)
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		r, found, err := tx.Memory(t.Context(), "alpha", item.LegacyID)
		if err != nil || !found {
			return fmt.Errorf("record: %v %v", found, err)
		}
		if r.ServerRevision != 1 || r.Content != item.Content {
			return fmt.Errorf("record changed: %+v", r)
		}
		var provenance map[string]json.RawMessage
		if err := json.Unmarshal(r.Provenance.(json.RawMessage), &provenance); err != nil {
			return err
		}
		var state importProvenance
		if err := json.Unmarshal(provenance[importProvenanceKey], &state); err != nil {
			return err
		}
		stamp := state.Sources[req.SourceNamespace+":"+item.LegacyID]
		if stamp.SnapshotJSON != item.SnapshotJSON || !strings.Contains(string(stamp.Metadata), "9007199254740993") {
			return fmt.Errorf("source bytes changed: %+v", stamp)
		}
		access, _, err := tx.MemoryAccess(t.Context(), "alpha", item.LegacyID)
		if err != nil {
			return err
		}
		if access.Count != 7 || access.BaselineKnown {
			return fmt.Errorf("access: %+v", access)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	count := int64(9)
	req.Memories[0].AccessCount = &count
	req.SourceSHA256 = strings.Repeat("d", 64)
	if got, err := ImportCurrent(t.Context(), store, "alpha", req); err != nil || got.Results[0].Action != "unchanged" {
		t.Fatalf("increased baseline: %+v %v", got, err)
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		record, _, err := tx.Memory(t.Context(), "alpha", item.LegacyID)
		if err == nil && (record.ServerRevision != 1 || record.CreatedAt != record.UpdatedAt) {
			return fmt.Errorf("baseline altered revision or timestamp: %+v", record)
		}
		access, _, accessErr := tx.MemoryAccess(t.Context(), "alpha", item.LegacyID)
		if accessErr == nil && access.Count != 9 {
			return fmt.Errorf("baseline delta: %+v", access)
		}
		if err != nil {
			return err
		}
		return accessErr
	}); err != nil {
		t.Fatal(err)
	}
	count = 8
	if got, err := ImportCurrent(t.Context(), store, "alpha", req); err != nil || got.Results[0].Action != "conflict" {
		t.Fatalf("regressed baseline: %+v %v", got, err)
	}
	other := importFixture("b36b4afa-be55-4436-8449-a9bb94df2372")
	req.Memories = []ImportCurrentItem{other}
	if got, err := ImportCurrent(t.Context(), store, "alpha", req); err != nil || got.Results[0].Action != "created" || *got.Results[0].GatewayID == item.LegacyID {
		t.Fatalf("same content distinct identity: %+v %v", got, err)
	}
	content := "native change"
	rev := int64(1)
	if _, err := Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{GatewayMemoryID: &item.LegacyID, BaseRevision: &rev, Content: &content}}); err != nil {
		t.Fatal(err)
	}
	req.Memories = []ImportCurrentItem{item}
	if got, err := ImportCurrent(t.Context(), store, "alpha", req); err != nil || got.Results[0].Action != "conflict" {
		t.Fatalf("native edit: %+v %v", got, err)
	}
}

func TestImportCurrentGlobalUnknownAndCollision(t *testing.T) {
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.AccessCount = nil
	req := ImportCurrentRequest{SourceNamespace: "one", SourceSHA256: strings.Repeat("b", 64), Memories: []ImportCurrentItem{item}}
	got, err := ImportCurrent(t.Context(), store, GlobalScopeIdent, req)
	if err != nil || got.Results[0].Action != "created" {
		t.Fatalf("global: %+v %v", got, err)
	}
	req.SourceNamespace = "two"
	if got, err := ImportCurrent(t.Context(), store, GlobalScopeIdent, req); err != nil || got.Results[0].Action != "conflict" {
		t.Fatalf("collision: %+v %v", got, err)
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		access, _, err := tx.MemoryAccess(t.Context(), GlobalScopeIdent, item.LegacyID)
		if err == nil && (access.Count != 0 || access.BaselineKnown) {
			return fmt.Errorf("unknown baseline: %+v", access)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImportCurrentExplicitMappingPreservesExistingProvenance(t *testing.T) {
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	typ := item.MemoryType
	first, importer, later := "first-writer", "importer", "later-caller"
	created, err := Push(t.Context(), store, "alpha", PushSource{AgentID: &first}, []PushItem{{Content: &item.Content, MemoryType: &typ, Provenance: json.RawMessage(`{"existing":{"large":9007199254740993}}`)}})
	if err != nil {
		t.Fatal(err)
	}
	item.GatewayID, item.BaseRevision = created.Results[0].GatewayMemoryID, created.Results[0].ServerRevision
	if err := RecordAccess(t.Context(), store, []AccessRef{{Project: "alpha", ID: *item.GatewayID}}); err != nil {
		t.Fatal(err)
	}
	req := ImportCurrentRequest{SourceNamespace: "mapped", SourceSHA256: strings.Repeat("c", 64), Memories: []ImportCurrentItem{item}, Source: PushSource{AgentID: &importer}}
	if got, err := ImportCurrent(t.Context(), store, "alpha", req); err != nil || got.Results[0].Action != "mapped" {
		t.Fatalf("mapping: %+v %v", got, err)
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		r, _, err := tx.Memory(t.Context(), "alpha", *item.GatewayID)
		if err != nil {
			return err
		}
		if r.ServerRevision != *item.BaseRevision+1 || !strings.Contains(string(r.Provenance.(json.RawMessage)), `"existing":{"large":9007199254740993}`) {
			return fmt.Errorf("existing provenance changed: %+v", r)
		}
		if r.SourceAgentID == nil || *r.SourceAgentID != importer {
			return fmt.Errorf("changed import did not record its caller: %+v", r.SourceAgentID)
		}
		access, _, err := tx.MemoryAccess(t.Context(), "alpha", r.ID)
		if err != nil {
			return err
		}
		if access.Count != 8 {
			return fmt.Errorf("existing observations lost: %+v", access)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	req.Source = PushSource{AgentID: &later}
	if got, err := ImportCurrent(t.Context(), store, "alpha", req); err != nil || got.Results[0].Action != "unchanged" {
		t.Fatalf("mapped retry with original base: %+v %v", got, err)
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		r, _, err := tx.Memory(t.Context(), "alpha", *item.GatewayID)
		if err == nil && (r.SourceAgentID == nil || *r.SourceAgentID != importer) {
			err = fmt.Errorf("unchanged import re-attributed the record: %+v", r.SourceAgentID)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	badRevision := *item.BaseRevision + 2
	item.BaseRevision = &badRevision
	req.Memories[0] = item
	if got, err := ImportCurrent(t.Context(), store, "alpha", req); err != nil || got.Results[0].Action != "conflict" {
		t.Fatalf("bad revision: %+v %v", got, err)
	}
}

func TestImportPlainSourceAndRefuseStructuredMapping(t *testing.T) {
	store := searchFixtureStore(t)
	structured := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	req := ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{structured}}
	response, err := ImportCurrent(t.Context(), store, "alpha", req)
	if err != nil || response.Results[0].Action != "created" {
		t.Fatalf("structured: %+v %v", response, err)
	}
	plain := importFixture("b36b4afa-be55-4436-8449-a9bb94df2372")
	plain.SnapshotJSON, plain.SemanticHash, plain.SourceRevision = "", "", 0
	req.Memories = []ImportCurrentItem{plain}
	response, err = ImportCurrent(t.Context(), store, "alpha", req)
	if err != nil || response.Results[0].Action != "created" {
		t.Fatalf("plain: %+v %v", response, err)
	}
	other := plain
	other.LegacyID = "c36b4afa-be55-4436-8449-a9bb94df2372"
	other.GatewayID = &structured.LegacyID
	base := int64(1)
	other.BaseRevision = &base
	req.Memories = []ImportCurrentItem{other}
	response, err = ImportCurrent(t.Context(), store, "alpha", req)
	if err != nil || response.Results[0].Action != "conflict" {
		t.Fatalf("structured mapping: %+v %v", response, err)
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		row, _, err := tx.Memory(t.Context(), "alpha", structured.LegacyID)
		if err != nil {
			return err
		}
		if len(row.OKF) == 0 || row.ConceptHash == nil || *row.ConceptHash != structured.SemanticHash {
			return fmt.Errorf("structured metadata lost: %+v", row)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImportSourceAccessMetadataCanAdvance(t *testing.T) {
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SourceMetadata = json.RawMessage(`{"access_count":7,"unknown":9007199254740993}`)
	request := ImportCurrentRequest{SourceNamespace: "source", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
	result, err := ImportCurrent(t.Context(), store, "alpha", request)
	if err != nil || result.Results[0].Action != "created" {
		t.Fatalf("first import %+v %v", result, err)
	}
	count := int64(9)
	request.Memories[0].AccessCount = &count
	request.Memories[0].SourceMetadata = json.RawMessage(`{"access_count":9,"unknown":9007199254740993}`)
	request.SourceSHA256 = strings.Repeat("b", 64)
	result, err = ImportCurrent(t.Context(), store, "alpha", request)
	if err != nil || result.Results[0].Action != "unchanged" {
		t.Fatalf("counter advance %+v %v", result, err)
	}
	request.Memories[0].SourceMetadata = json.RawMessage(`{"access_count":10,"unknown":9007199254740993}`)
	result, err = ImportCurrent(t.Context(), store, "alpha", request)
	if err != nil || result.Results[0].Action != "rejected" {
		t.Fatalf("counter mismatch %+v %v", result, err)
	}
}

func TestImportAggregatesSeparateDeviceContributions(t *testing.T) {
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	first := ImportCurrentRequest{SourceNamespace: "device-one", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
	result, err := ImportCurrent(t.Context(), store, "alpha", first)
	if err != nil || result.Results[0].Action != "created" {
		t.Fatalf("first %+v %v", result, err)
	}
	other := item
	other.GatewayID = result.Results[0].GatewayID
	other.BaseRevision = result.Results[0].ServerRevision
	count := int64(4)
	other.AccessCount = &count
	second := ImportCurrentRequest{SourceNamespace: "device-two", SourceSHA256: strings.Repeat("b", 64), Memories: []ImportCurrentItem{other}}
	for _, request := range []ImportCurrentRequest{second, first, second} {
		result, err = ImportCurrent(t.Context(), store, "alpha", request)
		if err != nil || (result.Results[0].Action != "mapped" && result.Results[0].Action != "unchanged") {
			t.Fatalf("contribution %+v %v", result, err)
		}
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		record, _, err := tx.Memory(t.Context(), "alpha", item.LegacyID)
		if err != nil {
			return err
		}
		if record.ServerRevision != 1 {
			return fmt.Errorf("access contribution changed content revision")
		}
		access, _, err := tx.MemoryAccess(t.Context(), "alpha", item.LegacyID)
		if err != nil {
			return err
		}
		if access.Count != 11 || access.BaselineKnown {
			return fmt.Errorf("aggregate %+v", access)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
