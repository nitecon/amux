package memory

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestRecallRecordRemovesOnlyRecognizedReceipts(t *testing.T) {
	original := json.RawMessage(`{"user":{"large":9007199254740993},"_amux_legacy_import":{"kind":"agent-memory-import-v1","snapshot_json":"old-secret"},"_amux_memory_current":{"kind":"legacy-snapshot-v1","snapshot_json":"current-secret"},"other":"kept"}`)
	before := string(original)
	record := storage.GatewayMemory{Content: "current", Provenance: original, OKF: json.RawMessage(`{"document":"sources and verifications"}`)}
	projected := RecallRecord(record)
	raw, err := json.Marshal(projected)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"old-secret", "current-secret", "_amux_legacy_import", "_amux_memory_current"} {
		if strings.Contains(string(raw), value) {
			t.Fatalf("internal receipt exposed: %s", raw)
		}
	}
	for _, value := range []string{"9007199254740993", "sources and verifications", "current", "kept"} {
		if !strings.Contains(string(raw), value) {
			t.Fatalf("user data lost: %s", raw)
		}
	}
	if string(record.Provenance.(json.RawMessage)) != before {
		t.Fatal("source record changed")
	}
	unknown := storage.GatewayMemory{Provenance: json.RawMessage(`{"_amux_memory_current":{"kind":"user-defined","value":123}}`)}
	got := RecallRecord(unknown)
	if string(got.Provenance.(json.RawMessage)) != string(unknown.Provenance.(json.RawMessage)) {
		t.Fatal("unrecognized provenance removed")
	}
}
