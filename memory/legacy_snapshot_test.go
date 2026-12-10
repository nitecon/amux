package memory

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

// Captured from the closed synthetic pinned agent-memory v1.13.11 fixture's
// memory_revisions row, without reserialization.
const pinnedLegacySnapshot = `{"body":"Fixture beta","content_raw":null,"tags":null,"project":"__global__","agent":null,"source_file":null,"memory_type":"user","superseded_by":null,"condenser_version":null,"okf":{"type":"Agent Memory/user","title":"Fixture beta","description":null,"resource":null,"status":"stable","stale_after":null,"generated_by":null,"generated_at":"2026-12-06T10:07:41.676557874+00:00","extensions":{"x-agent-memory-derived":{"by":"agent-memory/enrich@1","fields":["title"]}},"x-agent-memory":{"id":"a36b4afa-be55-4436-8449-a9bb94df2372","memory_type":"user","project":"__global__","scope":"global"}},"sources":[],"verifications":[],"relationships":[]}`
const pinnedLegacyHash = "3fd0e400e44442e512f46353aedbb1a510d9247d9664780f225809902d36579b"

func TestLegacySnapshotPinnedHashAndLosslessFields(t *testing.T) {
	got, err := ParseLegacySnapshot([]byte(pinnedLegacySnapshot), pinnedLegacyHash)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Raw, []byte(pinnedLegacySnapshot)) || string(got.Fields["tags"]) != "null" {
		t.Fatalf("source changed: %+v", got)
	}
	complex := strings.Replace(pinnedLegacySnapshot, `"tags":null`, `"tags":[]`, 1)
	complex = strings.Replace(complex, `"body":"Fixture beta"`, "\"body\":\"line\u2028literal\\\\u2028\"", 1)
	complex = strings.Replace(complex, `"extensions":{`, `"extensions":{"nested":{"big":9007199254740993},`, 1)
	complex = strings.Replace(complex, `"sources":[]`, `"sources":[{"source_key":"x","ordinal":0,"resource":"r","title":null,"author":null,"usage_count":9007199254740993,"usage_window_from":null,"usage_window_to":null,"last_modified":null,"metadata":{"n":9007199254740993}}]`, 1)
	sum := sha256.Sum256([]byte(complex))
	got, err = ParseLegacySnapshot([]byte(complex), fmt.Sprintf("%x", sum))
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Raw) != complex || string(got.Fields["tags"]) != "[]" || !bytes.Contains(got.Fields["sources"], []byte("9007199254740993")) {
		t.Fatalf("lossy snapshot: %s", got.Raw)
	}
	paired := strings.Replace(pinnedLegacySnapshot, `"body":"Fixture beta"`, `"body":"\ud83d\ude00"`, 1)
	sum = sha256.Sum256([]byte(paired))
	if _, err := ParseLegacySnapshot([]byte(paired), fmt.Sprintf("%x", sum)); err != nil {
		t.Fatalf("valid Unicode pair: %v", err)
	}
}

func TestLegacySnapshotRejectsIncompleteOrCorrupt(t *testing.T) {
	cases := []string{
		pinnedLegacySnapshot[:len(pinnedLegacySnapshot)-1],
		strings.Replace(pinnedLegacySnapshot, `"content_raw":null,`, "", 1),
		strings.Replace(pinnedLegacySnapshot, `"sources":[]`, `"sources":null`, 1),
		strings.Replace(pinnedLegacySnapshot, `"status":"stable"`, `"status":null`, 1),
		strings.Replace(pinnedLegacySnapshot, `"body":"Fixture beta"`, `"body":"x","body":"y"`, 1),
		strings.Replace(pinnedLegacySnapshot, `"body":"Fixture beta"`, `"body":"\ud800"`, 1),
		strings.Replace(pinnedLegacySnapshot, `"sources":[]`, `"sources":[{"resource":"x"}]`, 1),
	}
	for _, raw := range cases {
		sum := sha256.Sum256([]byte(raw))
		if _, err := ParseLegacySnapshot([]byte(raw), fmt.Sprintf("%x", sum)); err == nil {
			t.Errorf("accepted invalid snapshot: %s", raw)
		}
	}
	if _, err := ParseLegacySnapshot([]byte(pinnedLegacySnapshot), strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted wrong hash")
	}
}
