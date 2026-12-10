package storage

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestGatewayMemoryJSONPreservesProvenance(t *testing.T) {
	raw := []byte(`{"gateway_memory_id":"id","content":"text","provenance":{"array":[9007199254740993,{"unknown":-9007199254740993}]}}`)
	var record GatewayMemory
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	clear(raw)
	out, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range [][]byte{[]byte(`"gateway_memory_id":"id"`), []byte(`9007199254740993`), []byte(`-9007199254740993`)} {
		if !bytes.Contains(out, value) {
			t.Fatalf("missing %s in %s", value, out)
		}
	}
	if err := json.Unmarshal([]byte(`{"gateway_memory_id":"changed","content":4}`), &record); err == nil {
		t.Fatalf("invalid decode changed record: %+v %v", record, err)
	}
	unchanged, err := json.Marshal(record)
	if err != nil || !bytes.Equal(out, unchanged) {
		t.Fatalf("invalid decode changed record: %s %v", unchanged, err)
	}
	for _, input := range []string{`{}`, `{"provenance":null}`} {
		var empty GatewayMemory
		if err := json.Unmarshal([]byte(input), &empty); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(empty)
		if err != nil || !bytes.Contains(encoded, []byte(`"provenance":null`)) {
			t.Fatalf("null encoding: %s %v", encoded, err)
		}
	}
}
