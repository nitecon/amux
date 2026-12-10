package memory_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestCurrentMemoryProvenancePreservesLargeNumbers(t *testing.T) {
	ctx := t.Context()
	store, client, _ := currentMemoryGateway(t, "provenance-key")
	if err := store.InsertProject(ctx, storage.Project{Ident: "provenance", ChannelName: "provenance", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"nested":{"large":9007199254740993,"items":[1,{"negative":-9007199254740993,"unknown":[true,null,"keep"]}]}}`)
	content, typ := "initial provenance", "user"
	response, err := client.PushMemories(ctx, "provenance", []memory.PushItem{{Content: &content, MemoryType: &typ, Provenance: raw}})
	if err != nil || response == nil || len(response.Results) != 1 || response.Results[0].GatewayMemoryID == nil {
		t.Fatalf("seed: %+v %v", response, err)
	}
	id := *response.Results[0].GatewayMemoryID
	check := func(stage string) {
		t.Helper()
		err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			record, found, e := tx.Memory(ctx, "provenance", id)
			if e != nil {
				return e
			}
			if !found {
				t.Fatal("record missing")
			}
			actual, e := json.Marshal(record.Provenance)
			if e != nil {
				return e
			}
			var want, got bytes.Buffer
			if e = json.Compact(&want, raw); e != nil {
				return e
			}
			if e = json.Compact(&got, actual); e != nil {
				return e
			}
			if !bytes.Equal(want.Bytes(), got.Bytes()) {
				t.Errorf("%s provenance: got %s want %s", stage, got.Bytes(), want.Bytes())
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check("seed")
	changed := "updated provenance"
	if result, err := memory.UpdateCurrent(ctx, client, "provenance", id, &changed, nil, nil); err != nil || result.Action != "updated" {
		t.Fatalf("update %+v %v", result, err)
	}
	check("update")
	competing := &racingMemoryTransport{RecordTransport: client, client: client, project: "provenance", targetID: id}
	stale := "stale edit"
	if result, err := memory.UpdateCurrent(ctx, competing, "provenance", id, &stale, nil, nil); !errors.Is(err, memory.ErrRecordConflict) || result.Action != "conflict" {
		t.Fatalf("conflict %+v %v", result, err)
	}
	check("conflict")
}
