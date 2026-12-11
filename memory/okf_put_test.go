package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nitecon/amux/storage"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPutCurrentOKFStructuredCASAndProjection(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"content_raw":null`, `"content_raw":"prior raw body"`, 1)
	sum := sha256.Sum256([]byte(item.SnapshotJSON))
	item.SemanticHash = fmt.Sprintf("%x", sum)
	response, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || response.Results[0].GatewayID == nil {
		t.Fatalf("import %+v %v", response, err)
	}
	id := *response.Results[0].GatewayID
	transport := &structuredFixtureTransport{store: store}
	before, err := CurrentOKFDocument(ctx, transport, "alpha", id)
	if err != nil {
		t.Fatal(err)
	}
	document := "---\ntype: Decision\ntitle: Updated\ntags: [first, second]\nstatus: draft\nsources:\n- resource: https://example.test/reference\nverified:\n- by: reviewer\n  at: '2026-12-01'\ncustom: {n: 9007199254740993}\n---\nNew body with [link](https://example.test/link).\n"
	wrong := int64(99)
	if _, err = PutCurrentOKF(ctx, transport, "alpha", id, &wrong, strings.NewReader(document), false); err != ErrRecordConflict {
		t.Fatalf("semantic conflict %v", err)
	}
	result, err := PutCurrentOKF(ctx, transport, "alpha", id, nil, strings.NewReader(document), true)
	if err != nil || !result.Changed || !result.DryRun {
		t.Fatalf("preview %+v %v", result, err)
	}
	still, err := CurrentOKFDocument(ctx, transport, "alpha", id)
	if err != nil || still != before {
		t.Fatalf("preview wrote source %v", err)
	}
	result, err = PutCurrentOKF(ctx, transport, "alpha", id, nil, strings.NewReader(document), false)
	if err != nil || !result.Changed || result.SemanticRevision != item.SourceRevision+1 {
		t.Fatalf("put %+v %v", result, err)
	}
	current, err := CurrentRecord(ctx, transport, "alpha", id)
	if err != nil || current.Content != "New body with [link](https://example.test/link).\n" || len(current.Tags) != 2 {
		t.Fatalf("current %+v %v", current, err)
	}
	var root map[string]json.RawMessage
	var state currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(current.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &state) != nil {
		t.Fatal("current state missing")
	}
	var imported importProvenance
	if json.Unmarshal(root[importProvenanceKey], &imported) != nil || imported.Sources["fixture:"+id].SnapshotJSON != "" {
		t.Fatal("OKF put retained stale import snapshot")
	}
	snapshot, err := ParseLegacySnapshot([]byte(state.SnapshotJSON), state.SemanticHash)
	if err != nil {
		t.Fatal(err)
	}
	if string(snapshot.Fields["content_raw"]) != "null" || strings.Contains(string(gatewayMemoryProvenance(current.Provenance)), "prior raw body") {
		t.Fatal("OKF put retained prior raw body")
	}
	for _, part := range []string{`"producer":"okf-sources"`, `"producer":"okf-markdown"`, `"actor":"reviewer"`, `9007199254740993`} {
		if !strings.Contains(string(snapshot.Raw), part) {
			t.Errorf("snapshot missing %s: %s", part, snapshot.Raw)
		}
	}
	rendered, err := CurrentOKFDocument(ctx, transport, "alpha", id)
	if err != nil {
		t.Fatal(err)
	}
	again, err := PutCurrentOKF(ctx, transport, "alpha", id, nil, strings.NewReader(rendered), false)
	if err != nil || again.Changed {
		t.Fatalf("no-op %+v %v", again, err)
	}
}

func TestPutCurrentOKFUnchangedDocumentClearsPriorRaw(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"content_raw":null`, `"content_raw":"private prior raw"`, 1)
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"verifications":[]`, `"verifications":[{"actor":"reviewer","verified_at":"2026-01-01","verification_kind":"manual","metadata":{"n":9007199254740993}}]`, 1)
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"sources":[]`, `"sources":[{"source_key":"one","ordinal":0,"resource":"https://example.invalid/ref","title":"Source","author":null,"usage_count":3,"usage_window_from":null,"usage_window_to":null,"last_modified":null,"metadata":{"n":9007199254740993}}]`, 1)
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"relationships":[]`, `"relationships":[{"dst_memory_id":null,"dst_ref":"opaque:ref","relation":"links_to","confidence":"asserted","producer":"curated","ordinal":0,"metadata":{"n":9007199254740993}}]`, 1)
	before := legacySnapshotFixture(t, item.SnapshotJSON)
	sum := sha256.Sum256([]byte(item.SnapshotJSON))
	item.SemanticHash = fmt.Sprintf("%x", sum)
	_, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil {
		t.Fatal(err)
	}
	transport := &structuredFixtureTransport{store: store}
	document, err := CurrentOKFDocument(ctx, transport, "alpha", item.LegacyID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := PutCurrentOKF(ctx, transport, "alpha", item.LegacyID, nil, strings.NewReader(document), false)
	if err != nil || !result.Changed {
		t.Fatalf("put %+v err=%v", result, err)
	}
	record, err := CurrentRecord(ctx, transport, "alpha", item.LegacyID)
	if err != nil || strings.Contains(string(gatewayMemoryProvenance(record.Provenance)), "private prior raw") {
		t.Fatalf("prior raw retained, err=%v", err)
	}
	var root map[string]json.RawMessage
	var state currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &state) != nil {
		t.Fatal("missing current state")
	}
	after, err := ParseLegacySnapshot([]byte(state.SnapshotJSON), state.SemanticHash)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range before.Fields {
		if key != "content_raw" && !bytes.Equal(after.Fields[key], value) {
			t.Errorf("field %s changed", key)
		}
	}
	if string(after.Fields["content_raw"]) != "null" || state.SemanticRevision != item.SourceRevision+1 || record.ServerRevision <= 1 {
		t.Fatalf("incorrect cleanup state: %+v", state)
	}
	result, err = PutCurrentOKF(ctx, transport, "alpha", item.LegacyID, nil, strings.NewReader(document), false)
	if err != nil || result.Changed {
		t.Fatalf("second put %+v err=%v", result, err)
	}
}

// Set AMUX_OKF_PUT_REFERENCE_FIXTURE to an isolated pinned fixture directory
// containing before.json, input.md and after.json to compare the exact source
// snapshot serialization, independently of the gateway's envelope.
func TestPutSnapshotPinnedFixture(t *testing.T) {
	dir := os.Getenv("AMUX_OKF_PUT_REFERENCE_FIXTURE")
	if dir == "" {
		t.Skip("pinned OKF put fixture not configured")
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	raw := bytes.TrimSpace(read("before.json"))
	sum := sha256.Sum256(raw)
	snapshot, err := ParseLegacySnapshot(raw, fmt.Sprintf("%x", sum))
	if err != nil {
		t.Fatal(err)
	}
	concept, err := semanticParseConcept(string(read("input.md")))
	if err != nil {
		t.Fatal(err)
	}
	got, err := projectOKFPut(snapshot, concept, nil, GlobalScopeIdent)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.TrimSpace(read("after.json"))
	var expected map[string]json.RawMessage
	if err := json.Unmarshal(want, &expected); err != nil {
		t.Fatal(err)
	}
	expected["content_raw"] = json.RawMessage("null")
	want = appendLegacyOrderedObject(nil, expected, legacySnapshotFieldOrder)
	if !bytes.Equal(got.Raw, want) {
		t.Fatalf("pinned snapshot mismatch\ngot:  %s\nwant: %s", got.Raw, want)
	}
}

func TestPutRelationshipsAuthorizedScopeAndRetainedProducer(t *testing.T) {
	raw := strings.Replace(pinnedLegacySnapshot, `"relationships":[]`, `"relationships":[{"dst_memory_id":null,"dst_ref":"opaque","relation":"derived_from","confidence":"asserted","producer":"manual","ordinal":0,"metadata":{"n":9007199254740993}},{"dst_memory_id":null,"dst_ref":"old","relation":"links_to","confidence":"extracted","producer":"okf-markdown","ordinal":0,"metadata":{}}]`, 1)
	sum := sha256.Sum256([]byte(raw))
	snapshot, err := ParseLegacySnapshot([]byte(raw), fmt.Sprintf("%x", sum))
	if err != nil {
		t.Fatal(err)
	}
	known := "b36b4afa-be55-4436-8449-a9bb94df2372"
	unknown := "c36b4afa-be55-4436-8449-a9bb94df2372"
	document := "---\ntype: Decision\n---\n[known](/memories/" + known + ".md) [unknown](/memories/" + unknown + ".md)\n"
	concept, err := semanticParseConcept(document)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := projectOKFPut(snapshot, concept, []storage.GatewayMemory{{ID: known, ProjectIdent: "alpha"}}, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Target   string          `json:"dst_ref"`
		ID       *string         `json:"dst_memory_id"`
		Producer string          `json:"producer"`
		Metadata json.RawMessage `json:"metadata"`
	}
	if err = json.Unmarshal(updated.Fields["relationships"], &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("edges %s", updated.Fields["relationships"])
	}
	for _, row := range rows {
		switch row.Producer {
		case "manual":
			if row.Target != "opaque" || !strings.Contains(string(row.Metadata), "9007199254740993") {
				t.Fatalf("manual edge %+v", row)
			}
		case "okf-markdown":
			switch row.Target {
			case "/memories/" + known + ".md":
				if row.ID == nil || *row.ID != known {
					t.Fatalf("authorized edge %+v", row)
				}
			case "/memories/" + unknown + ".md":
				if row.ID != nil {
					t.Fatalf("unknown edge resolved %+v", row)
				}
			default:
				t.Fatalf("stale edge retained %+v", row)
			}
		}
	}
}

func TestPutCurrentOKFConcurrentGatewayRevisionConflict(t *testing.T) {
	gateway, _, record := structuredFixture(t)
	ctx := t.Context()
	other := &structuredFixtureTransport{store: gateway.store}
	gateway.beforePush = func() {
		body := "concurrent body"
		if _, err := UpdateCurrent(ctx, other, "alpha", record.ID, &body, nil, nil); err != nil {
			t.Errorf("concurrent edit: %v", err)
		}
	}
	_, err := PutCurrentOKF(ctx, gateway, "alpha", record.ID, nil, strings.NewReader("---\ntype: Decision\n---\nput body\n"), false)
	var rejected *RecordMutationError
	if !errors.As(err, &rejected) || rejected.Result.Action != "conflict" {
		t.Fatalf("expected CAS conflict, got %v", err)
	}
	current, e := CurrentRecord(ctx, other, "alpha", record.ID)
	if e != nil || current.Content != "concurrent body" {
		t.Fatalf("concurrent result %+v %v", current, e)
	}
}

type touchedOKFReader struct{ touched bool }

func (r *touchedOKFReader) Read([]byte) (int, error) {
	r.touched = true
	return 0, errors.New("reader touched")
}
func TestPutCurrentOKFCanceledBeforeRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := &touchedOKFReader{}
	_, err := PutCurrentOKF(ctx, nil, "alpha", "", nil, reader, true)
	if !errors.Is(err, context.Canceled) || reader.touched {
		t.Fatalf("err=%v touched=%v", err, reader.touched)
	}
}
func TestPutCurrentOKFOversizedPreviewDoesNotWrite(t *testing.T) {
	gateway, _, record := structuredFixture(t)
	input := "---\ntype: Decision\n---\n" + strings.Repeat("x", OKFMaxDocumentBytes)
	if len(input) >= okfCodecMaxDocumentBytes {
		t.Fatal("fixture exceeds parser limit")
	}
	for _, dry := range []bool{true, false} {
		_, err := PutCurrentOKF(t.Context(), gateway, "alpha", record.ID, nil, strings.NewReader(input), dry)
		if err == nil || !strings.Contains(err.Error(), "byte limit") {
			t.Fatalf("dry=%v error=%v", dry, err)
		}
	}
	if gateway.writes != 0 {
		t.Fatalf("invalid document caused %d writes", gateway.writes)
	}
}

func TestPutOKFSnapshotlessRecovery(t *testing.T) {
	ctx := t.Context()
	base, _, record := structuredFixture(t)
	record.Provenance = nil
	if err := base.store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		return tx.UpdateMemory(ctx, record)
	}); err != nil {
		t.Fatal(err)
	}
	gateway := &okfImportFixtureTransport{structuredFixtureTransport: base}
	document := "---\ntype: Decision\n---\nedited body\n"
	_, err := PutOKF(ctx, gateway, "alpha", record.ID, nil, strings.NewReader(document), false)
	if err == nil || !strings.Contains(err.Error(), "amux memory okf put --file FILE new") {
		t.Fatalf("missing recovery command: %v", err)
	}
	result, err := PutOKF(ctx, gateway, "alpha", "new", nil, strings.NewReader(document), false)
	if err != nil || !result.Created || result.GatewayMemoryID == record.ID {
		t.Fatalf("recovery result %+v, error %v", result, err)
	}
	original, err := CurrentRecord(ctx, gateway, "alpha", record.ID)
	if err != nil || original.ServerRevision != record.ServerRevision || original.Content != record.Content {
		t.Fatalf("original record %+v, error %v", original, err)
	}
}
