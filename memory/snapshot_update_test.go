package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func legacySnapshotFixture(t *testing.T, raw string) *LegacySnapshot {
	t.Helper()
	sum := sha256.Sum256([]byte(raw))
	snapshot, err := ParseLegacySnapshot([]byte(raw), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestUpdateLegacySnapshotPreservesFieldsAndUsesPinnedSerialization(t *testing.T) {
	base := strings.Replace(pinnedLegacySnapshot,
		`"extensions":{"x-agent-memory-derived":{"by":"agent-memory/enrich@1","fields":["title"]}}`,
		`"extensions":{"x-agent-memory-derived":{"by":"agent-memory/enrich@1","fields":["title"]},"x-custom":{"n":9007199254740993,"label":"<keep>"}}`, 1)
	base = strings.Replace(base, `"verifications":[]`, `"verifications":[{"actor":"human:reviewer","verified_at":"2026-12-01T00:00:00Z","verification_kind":"review","metadata":{"x-proof":{"n":9007199254740993}}}]`, 1)
	snapshot := legacySnapshotFixture(t, base)

	noop, changed, err := UpdateLegacySnapshot(snapshot, nil, nil, nil)
	if err != nil || changed || !bytes.Equal(noop.Raw, []byte(base)) {
		t.Fatalf("no-op changed=%v err=%v raw=%s", changed, err, noop.Raw)
	}

	newBody := "<new>\u2028\nbody"
	tags := []string{"z", "<tag>", "a", "z"}
	memoryType := "  reference  "
	updated, changed, err := UpdateLegacySnapshot(snapshot, &newBody, &memoryType, &tags)
	if err != nil || !changed {
		t.Fatalf("update changed=%v err=%v", changed, err)
	}
	expectedBody := "\"body\":\"<new>\u2028\\nbody\",\"content_raw\":null,\"tags\":[\"<tag>\",\"a\",\"z\"]"
	expected := strings.Replace(base, `"body":"Fixture beta","content_raw":null,"tags":null`, expectedBody, 1)
	expected = strings.ReplaceAll(expected, `"memory_type":"user"`, `"memory_type":"reference"`)
	expected = strings.Replace(expected, `"type":"Agent Memory/user"`, `"type":"Agent Memory/reference"`, 1)
	expected = strings.Replace(expected, `"verifications":[{"actor":"human:reviewer","verified_at":"2026-12-01T00:00:00Z","verification_kind":"review","metadata":{"x-proof":{"n":9007199254740993}}}]`, `"verifications":[]`, 1)
	if string(updated.Raw) != expected {
		t.Fatalf("updated bytes mismatch\n got: %s\nwant: %s", updated.Raw, expected)
	}
	sum := sha256.Sum256([]byte(expected))
	if _, err := ParseLegacySnapshot(updated.Raw, hex.EncodeToString(sum[:])); err != nil {
		t.Fatalf("updated source hash does not cover exact serialized snapshot: %v", err)
	}
	if !bytes.Contains(updated.Raw, []byte(`"n":9007199254740993`)) || !bytes.Contains(updated.Raw, []byte(`"label":"<keep>"`)) {
		t.Fatalf("opaque JSON metadata changed: %s", updated.Raw)
	}
	if !bytes.Equal(updated.Fields["sources"], snapshot.Fields["sources"]) || !bytes.Equal(updated.Fields["relationships"], snapshot.Fields["relationships"]) {
		t.Fatal("source or relationship metadata changed")
	}
	var verifications []json.RawMessage
	if err := json.Unmarshal(updated.Fields["verifications"], &verifications); err != nil || len(verifications) != 0 {
		t.Fatalf("verifications=%s err=%v", updated.Fields["verifications"], err)
	}

	secondBody := "second edit"
	repeated, changed, err := UpdateLegacySnapshot(updated, &secondBody, nil, nil)
	if err != nil || !changed || string(repeated.Fields["content_raw"]) != "null" {
		t.Fatalf("repeated edit content_raw=%s changed=%v err=%v", repeated.Fields["content_raw"], changed, err)
	}
}

func TestUpdateLegacySnapshotPreservesNullAndEmptyTagsAndClearsSupersession(t *testing.T) {
	snapshot := legacySnapshotFixture(t, pinnedLegacySnapshot)
	empty := []string{}
	updated, changed, err := UpdateLegacySnapshot(snapshot, nil, nil, &empty)
	if err != nil || !changed || string(updated.Fields["tags"]) != "[]" {
		t.Fatalf("empty tags=%s changed=%v err=%v", updated.Fields["tags"], changed, err)
	}
	noop, changed, err := UpdateLegacySnapshot(updated, nil, nil, &empty)
	if err != nil || changed || !bytes.Equal(noop.Raw, updated.Raw) {
		t.Fatalf("empty-tag no-op changed=%v err=%v", changed, err)
	}

	superseded := strings.Replace(pinnedLegacySnapshot, `"superseded_by":null`, `"superseded_by":"replacement-id"`, 1)
	supersededSnapshot := legacySnapshotFixture(t, superseded)
	cleared, changed, err := UpdateLegacySnapshot(supersededSnapshot, nil, nil, nil)
	if err != nil || !changed || string(cleared.Fields["superseded_by"]) != "null" {
		t.Fatalf("superseded clear=%s changed=%v err=%v", cleared.Fields["superseded_by"], changed, err)
	}

	blank := " \t "
	referenceRaw := strings.ReplaceAll(pinnedLegacySnapshot, `"memory_type":"user"`, `"memory_type":"reference"`)
	referenceRaw = strings.Replace(referenceRaw, `"type":"Agent Memory/user"`, `"type":"Agent Memory/reference"`, 1)
	referenceSnapshot := legacySnapshotFixture(t, referenceRaw)
	userType, changed, err := UpdateLegacySnapshot(referenceSnapshot, nil, &blank, nil)
	if err != nil || !changed || string(userType.Fields["memory_type"]) != `"user"` || !bytes.Contains(userType.Fields["okf"], []byte(`"type":"Agent Memory/user"`)) {
		t.Fatalf("blank type update changed=%v err=%v raw=%s", changed, err, userType.Raw)
	}
}

func TestUpdateLegacySnapshotClearsRawOnMetadataEditAndNoop(t *testing.T) {
	raw := strings.Replace(pinnedLegacySnapshot, `"content_raw":null`, `"content_raw":"old private body"`, 1)
	tagsValue := []string{"new-tag"}
	for _, tags := range []*[]string{nil, &tagsValue} {
		updated, changed, err := UpdateLegacySnapshot(legacySnapshotFixture(t, raw), nil, nil, tags)
		if err != nil || !changed || string(updated.Fields["content_raw"]) != "null" || bytes.Contains(updated.Raw, []byte("old private body")) {
			t.Fatalf("raw retained on edit: changed=%v err=%v", changed, err)
		}
	}
}

func TestUpdateLegacySnapshotRawOnlyPreservesVerifications(t *testing.T) {
	raw := strings.Replace(pinnedLegacySnapshot, `"content_raw":null`, `"content_raw":"old private body"`, 1)
	raw = strings.Replace(raw, `"verifications":[]`, `"verifications":[{"actor":"reviewer","verified_at":"2026-01-01","verification_kind":"manual","metadata":{"n":9007199254740993}}]`, 1)
	before := legacySnapshotFixture(t, raw)
	updated, changed, err := UpdateLegacySnapshot(before, nil, nil, nil)
	if err != nil || !changed {
		t.Fatalf("cleanup changed=%v err=%v", changed, err)
	}
	for key, value := range before.Fields {
		if key != "content_raw" && !bytes.Equal(updated.Fields[key], value) {
			t.Errorf("field %s changed", key)
		}
	}
	if string(updated.Fields["content_raw"]) != "null" {
		t.Fatal("prior raw remains")
	}
	_, changed, err = UpdateLegacySnapshot(updated, nil, nil, nil)
	if err != nil || changed {
		t.Fatalf("repeat changed=%v err=%v", changed, err)
	}
}

func TestUpdateLegacySnapshotRejectsUnknownTypedFields(t *testing.T) {
	raw := strings.TrimSuffix(pinnedLegacySnapshot, "}") + `,"future_field":true}`
	snapshot := legacySnapshotFixture(t, raw)
	content := "changed"
	if _, _, err := UpdateLegacySnapshot(snapshot, &content, nil, nil); err == nil {
		t.Fatal("accepted a future root field that typed snapshot serialization would drop")
	}
}

func TestAppendLegacyJSONStringMatchesSerdeJSONEscapes(t *testing.T) {
	controls := make([]rune, 32)
	for i := range controls {
		controls[i] = rune(i)
	}
	value := string(controls) + `"\/<> &` + "\u2028\u2029"
	got := string(appendLegacyJSONString(nil, value))
	want := `"\u0000\u0001\u0002\u0003\u0004\u0005\u0006\u0007\b\t\n\u000b\f\r\u000e\u000f\u0010\u0011\u0012\u0013\u0014\u0015\u0016\u0017\u0018\u0019\u001a\u001b\u001c\u001d\u001e\u001f\"\\/<> &` + "\u2028\u2029" + `"`
	if got != want {
		t.Fatalf("JSON string encoding\n got: %q\nwant: %q", got, want)
	}
}

func TestUpdateLegacySnapshotPreservesPinnedFieldsWithoutPriorBody(t *testing.T) {
	const id = "a36b4afa-be55-4436-8449-a9bb94df2372"
	raw := `{"body":"Fixture beta","content_raw":null,"tags":["a","z"],"project":"fixture-project","agent":"agent:fixture","source_file":"fixture.md","memory_type":"user","superseded_by":"bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb","condenser_version":null,"okf":{"type":"Agent Memory/user","title":"Fixture beta","description":null,"resource":null,"status":"stable","stale_after":null,"generated_by":"agent:fixture","generated_at":"2026-12-01T00:00:00Z","extensions":{"x-big":{"n":9007199254740993},"x-html":"<keep>"},"x-agent-memory":{"id":"` + id + `","memory_type":"user","project":"fixture-project","scope":"project"}},"sources":[{"source_key":"fixture","ordinal":0,"resource":"source:fixture","title":"Fixture source","author":"agent:fixture","usage_count":5,"usage_window_from":"2026-11-01","usage_window_to":"2026-12-01","last_modified":"2026-12-01","metadata":{"x-big":9007199254740993}}],"verifications":[{"actor":"human:reviewer","verified_at":"2026-12-01T00:00:00Z","verification_kind":"review","metadata":{"x-proof":{"n":9007199254740993}}}],"relationships":[{"dst_memory_id":null,"dst_ref":"memory://fixture/other","relation":"derived_from","confidence":"asserted","producer":"curated","ordinal":0,"metadata":{"x-edge":"<keep>"}}]}`
	snapshot := legacySnapshotFixture(t, raw)
	content := "<new>\u2028\nbody"
	tags := []string{"z", "<tag>", "a", "z"}
	memoryType := "reference"
	updated, changed, err := UpdateLegacySnapshot(snapshot, &content, &memoryType, &tags)
	if err != nil || !changed {
		t.Fatalf("update changed=%v err=%v", changed, err)
	}
	const pinnedSnapshot = `{"body":"<new> \nbody","content_raw":"Fixture beta","tags":["<tag>","a","z"],"project":"fixture-project","agent":"agent:fixture","source_file":"fixture.md","memory_type":"reference","superseded_by":null,"condenser_version":null,"okf":{"type":"Agent Memory/reference","title":"Fixture beta","description":null,"resource":null,"status":"stable","stale_after":null,"generated_by":"agent:fixture","generated_at":"2026-12-01T00:00:00Z","extensions":{"x-big":{"n":9007199254740993},"x-html":"<keep>"},"x-agent-memory":{"id":"a36b4afa-be55-4436-8449-a9bb94df2372","memory_type":"reference","project":"fixture-project","scope":"project"}},"sources":[{"source_key":"fixture","ordinal":0,"resource":"source:fixture","title":"Fixture source","author":"agent:fixture","usage_count":5,"usage_window_from":"2026-11-01","usage_window_to":"2026-12-01","last_modified":"2026-12-01","metadata":{"x-big":9007199254740993}}],"verifications":[],"relationships":[{"dst_memory_id":null,"dst_ref":"memory://fixture/other","relation":"derived_from","confidence":"asserted","producer":"curated","ordinal":0,"metadata":{"x-edge":"<keep>"}}]}`
	// Preserve the pinned fixture as evidence, excluding its prior-body copy.
	expected := strings.Replace(pinnedSnapshot, `"content_raw":"Fixture beta"`, `"content_raw":null`, 1)
	if !bytes.Equal(updated.Raw, []byte(expected)) {
		t.Fatalf("serialized update differs from expected fields\n got: %s\nwant: %s", updated.Raw, expected)
	}
}

func TestUpdateLegacySnapshotRejectsNonStringTagsWithoutTagPatch(t *testing.T) {
	for _, rawTags := range []string{`[null]`, `[1]`, `{"tag":true}`} {
		raw := strings.Replace(pinnedLegacySnapshot, `"tags":null`, `"tags":`+rawTags, 1)
		snapshot := legacySnapshotFixture(t, raw)
		content := "changed"
		if _, _, err := UpdateLegacySnapshot(snapshot, &content, nil, nil); err == nil {
			t.Fatalf("accepted unsupported source tags %s", rawTags)
		}
	}
}
