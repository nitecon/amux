package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSpecRenderingPreservesRawPrecisionAndFields(t *testing.T) {
	raw := json.RawMessage(`{"data":{"large":9007199254740993,"literal":"<keep>"},"provenance":{"idempotency_key":"key","request_id":"req","created_at":9007199254740993,"replay":false,"workflow_run_id":null,"actor":{"display_name":"A"},"authorization":{"boundary":"test"},"generated_resources":{"artifact_id":"id"},"warnings":[]}}`)
	got, err := RenderSpecMutation("imported spec", raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"imported spec\nprovenance:", "created_at: 9007199254740993", `"large": 9007199254740993`, `"literal": "<keep>"`, `generated_resources: {"artifact_id":"id"}`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "comment_id") || strings.Contains(got, `\u003c`) {
		t.Fatalf("fabricated/escaped output %q", got)
	}
	read, err := RenderSpecRead("spec manifest", json.RawMessage(`{"data":{"large":9007199254740993},"chunking_status":{"status":"ready","current_chunk_count":2,"stale_chunk_count":0,"superseded_chunk_count":0,"failed_addresses":["x"]}}`))
	if err != nil || !strings.Contains(read, "status=ready current=2 stale=0 superseded=0 failed=1") || !strings.Contains(read, "failed_addresses: x") || !strings.Contains(read, "9007199254740993") {
		t.Fatalf("read=%q %v", read, err)
	}
}
