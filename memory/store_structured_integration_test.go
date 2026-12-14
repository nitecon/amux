package memory_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestStoreCurrentCreatesStructuredRecordWithKnownBaseline(t *testing.T) {
	ctx := t.Context()
	store, client, _ := currentMemoryGateway(t, "fixture-key")
	if err := store.InsertProject(ctx, storage.Project{Ident: "records", ChannelName: "records", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"---\r\nA headline: explanation\r\nhttps://example.test/a", "No final newline \u2028 <>&", "Heading\n"} {
		result, err := memory.StoreCurrent(ctx, client, "records", memory.StoreRequest{Content: body, MemoryType: " REFERENCE ", Tags: []string{" first ", "first", "second"}})
		if err != nil || result.Action != "created" || result.GatewayMemoryID == nil || result.ServerRevision == nil || result.ContentHash == nil {
			t.Fatalf("store %+v %v", result, err)
		}
		record, err := memory.CurrentRecord(ctx, client, "records", *result.GatewayMemoryID)
		if err != nil || record.Content != body || record.MemoryType != "reference" || !reflect.DeepEqual(record.Tags, []string{"first", "second"}) || record.ConceptHash == nil || len(record.OKF) == 0 || record.ContentHash != *result.ContentHash {
			t.Fatalf("record %+v %v", record, err)
		}
		var count storage.GatewayMemoryAccess
		var found bool
		err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			var e error
			count, found, e = tx.MemoryAccess(ctx, "records", record.ID)
			return e
		})
		if err != nil || !found || !count.BaselineKnown || count.Count != 0 {
			t.Fatalf("access %+v found=%v err=%v", count, found, err)
		}
		document, err := memory.CurrentOKFDocument(ctx, client, "records", record.ID)
		provenance, _ := json.Marshal(record.Provenance)
		if err != nil || !strings.Contains(string(provenance), "x-agent-memory-derived") {
			t.Fatalf("derived document=%q err=%v", document, err)
		}
		preview, err := memory.EnrichCurrent(ctx, client, "records", []string{record.ID}, false)
		if err != nil || preview.Items[0].Action != "unchanged" {
			t.Fatalf("enrich %+v %v", preview, err)
		}
		changed := body + " edited"
		updated, err := memory.UpdateCurrent(ctx, client, "records", record.ID, &changed, nil, nil)
		if err != nil || updated.Action != "updated" {
			t.Fatalf("update %+v %v", updated, err)
		}
		latest, err := memory.CurrentRecord(ctx, client, "records", record.ID)
		if err != nil || latest.Content != changed || latest.ConceptHash == nil {
			t.Fatalf("updated %+v %v", latest, err)
		}
	}
	same := "Synthetic duplicate store"
	a, err := memory.StoreCurrent(ctx, client, "records", memory.StoreRequest{Content: same, MemoryType: "user"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := memory.StoreCurrent(ctx, client, "records", memory.StoreRequest{Content: same, MemoryType: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Action != "created" || b.Action != "created" || *a.GatewayMemoryID == *b.GatewayMemoryID {
		t.Fatalf("duplicate stores %+v %+v", a, b)
	}
}

func TestStoreCurrentUncertainReceiptDoesNotRetryOrAttachSourceHeaders(t *testing.T) {
	calls := 0
	var observed []http.Header
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		observed = append(observed, r.Header.Clone())
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/push") {
			_, _ = io.WriteString(w, `{"project_ident":"records","results":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"created":true,"dry_run":false,"semantic_revision":1}`)
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "fixture", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	body, typ := "fixture", "user"
	_, err = client.PushMemoriesWithSource(ctx, "records", memory.PushSource{}, []memory.PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = memory.StoreCurrent(ctx, client, "records", memory.StoreRequest{Content: body, MemoryType: typ})
	if err == nil || !strings.Contains(err.Error(), "uncertain") || calls != 2 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
	if observed[0].Get("X-Agent-Hostname") != observed[1].Get("X-Agent-Hostname") {
		t.Fatalf("hostname differs: %v", observed)
	}
	for _, key := range []string{"X-Agent-Id", "X-Memory-Client-Id", "X-Memory-Client-Version"} {
		if observed[0].Get(key) != observed[1].Get(key) || observed[1].Get(key) != "" {
			t.Fatalf("source header %s differs: %v", key, observed)
		}
	}
}

func TestStoreCurrentRejectsOversizeBeforeRequest(t *testing.T) {
	calls := 0
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; _ = json.NewEncoder(w).Encode(map[string]any{}) }))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "fixture", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, err = memory.StoreCurrent(t.Context(), client, "alpha", memory.StoreRequest{Content: strings.Repeat("x", 1<<20), MemoryType: "user"})
	if err == nil || !strings.Contains(err.Error(), "byte limit") || calls != 0 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}
