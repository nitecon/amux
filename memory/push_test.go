package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestMemoryPushRejectsExhaustedScopeRevision(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error { return tx.FloorMemoryRevision(ctx, "alpha", math.MaxInt64) }); err != nil {
		t.Fatal(err)
	}
	_, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: strPtr("new"), MemoryType: strPtr("user")}})
	if err == nil || !strings.Contains(err.Error(), "revision exhausted") {
		t.Fatalf("exhausted revision error: %v", err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		rev, err := tx.Revision(ctx, "alpha")
		if err != nil {
			return err
		}
		if rev != math.MaxInt64 {
			t.Errorf("clock changed: %d", rev)
		}
		rows, err := tx.SearchRecords(ctx, "alpha", storage.GatewayMemoryCriteria{Limit: 10})
		if err == nil && len(rows) != 0 {
			t.Errorf("created records: %+v", rows)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayMemoryPushRetainsRecordsLinksAndRevisionOrder(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway-memory-push.sqlite")
	store, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertProject(ctx, storage.Project{Ident: "push-demo", ChannelName: "internal", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	source := PushSource{AgentID: strPtr("agent-a"), Hostname: strPtr("host-a"), ClientID: strPtr("client-a"), ClientVersion: strPtr("1.2")}
	push := func(items ...PushItem) *PushResponse {
		t.Helper()
		got, err := Push(ctx, store, "push-demo", source, items)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	item := PushItem{LocalMemoryID: strPtr("local-1"), ProjectIdent: strPtr("  "), Content: strPtr("retain this memory"), MemoryType: strPtr("project"), Tags: &[]string{"first", "first", " second "}}
	created := push(item)
	if created.ServerRevision != 1 || created.Results[0].Action != "created" {
		t.Fatalf("create=%+v", created)
	}
	absentDelete := PushItem{
		LocalMemoryID: strPtr("missing-local"), GatewayMemoryID: strPtr("already-absent"),
		BaseRevision: int64Ptr(99), ContentHash: strPtr("local-content-hash"), Tombstone: []byte(`true`),
	}
	for range 2 {
		response := push(absentDelete)
		result := response.Results[0]
		if response.ServerRevision != 1 || result.Action != "tombstoned" || result.Error != nil ||
			result.ServerRevision == nil || *result.ServerRevision != 1 ||
			result.GatewayMemoryID == nil || *result.GatewayMemoryID != "already-absent" ||
			result.LocalMemoryID == nil || *result.LocalMemoryID != "missing-local" ||
			result.ContentHash == nil || *result.ContentHash != "local-content-hash" {
			t.Fatalf("absent tombstone receipt: %+v", response)
		}
	}
	unknownWrite := push(PushItem{GatewayMemoryID: strPtr("already-absent"), Content: strPtr("must not create"), MemoryType: strPtr("project")})
	result := unknownWrite.Results[0]
	if unknownWrite.ServerRevision != 1 || result.Action != "rejected" || result.Error == nil || *result.Error != "gateway_memory_id was not found for this project" {
		t.Fatalf("ordinary push to missing ID: %+v", unknownWrite)
	}
	id := *created.Results[0].GatewayMemoryID
	linked := push(item)
	if linked.ServerRevision != 1 || linked.Results[0].Action != "linked" {
		t.Fatalf("repeat push=%+v", linked)
	}
	update := item
	update.GatewayMemoryID = &id
	update.BaseRevision = int64Ptr(1)
	update.Content = strPtr("retained edited memory")
	updated := push(update)
	if updated.ServerRevision != 2 || updated.Results[0].Action != "updated" {
		t.Fatalf("update=%+v", updated)
	}
	stale := update
	stale.BaseRevision = int64Ptr(1)
	stale.Content = strPtr("stale competing edit")
	conflict := push(stale)
	if conflict.ServerRevision != 2 || conflict.Results[0].Action != "conflict" || conflict.Results[0].Conflict == nil || conflict.Results[0].Conflict.RemoteServerRevision != 2 {
		t.Fatalf("conflict=%+v", conflict)
	}
	badScope := item
	badScope.Scope = strPtr("global")
	badProject := item
	badProject.ProjectIdent = strPtr("other")
	for _, bad := range []PushItem{badScope, badProject} {
		if got := push(bad); got.Results[0].Action != "rejected" {
			t.Fatalf("invalid item result=%+v", got.Results[0])
		}
	}
	deleted := PushItem{GatewayMemoryID: &id, LocalMemoryID: strPtr("local-1"), BaseRevision: int64Ptr(2), Tombstone: []byte(`{"deleted":true,"deleted_at":123,"reason":"forget"}`)}
	staleAttempt := deleted
	staleAttempt.BaseRevision = int64Ptr(1)
	if response := push(staleAttempt); response.ServerRevision != 2 || response.Results[0].Action != "conflict" {
		t.Fatalf("stale deletion must preserve current record: %+v", response)
	}
	tombstoned := push(deleted)
	if tombstoned.ServerRevision != 3 || tombstoned.Results[0].Action != "tombstoned" {
		t.Fatalf("tombstone=%+v", tombstoned)
	}
	staleDelete := push(deleted)
	if staleDelete.ServerRevision != 3 || staleDelete.Results[0].Action != "tombstoned" {
		t.Fatalf("stale tombstone retry=%+v", staleDelete)
	}
	deleted.BaseRevision = int64Ptr(3)
	linkedDelete := push(deleted)
	if linkedDelete.ServerRevision != 3 || linkedDelete.Results[0].Action != "tombstoned" {
		t.Fatalf("repeat tombstone=%+v", linkedDelete)
	}
	pulled, err := Pull(ctx, store, "push-demo", PullRequest{IncludeTombstones: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(pulled.Memories) != 0 || len(pulled.Tombstones) != 0 || pulled.ServerRevision != 3 {
		t.Fatalf("deleted memory remains=%+v", pulled)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	item.BaseRevision = int64Ptr(2)
	replayed, err := Push(ctx, store, "push-demo", source, []PushItem{item})
	if err != nil {
		t.Fatal(err)
	}
	if replayed.ServerRevision != 3 || replayed.Results[0].Action != "rejected" {
		t.Fatalf("stale linked replay=%+v", replayed)
	}
}

func TestGatewayMemoryPushGlobalAndMissingProjectResults(t *testing.T) {
	ctx := context.Background()
	store, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "gateway-memory-global.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	item := PushItem{LocalMemoryID: strPtr("global-local"), Scope: strPtr("global"), Content: strPtr("user preference"), MemoryType: strPtr("preference")}
	response, err := Push(ctx, store, GlobalScopeIdent, PushSource{}, []PushItem{item})
	if err != nil {
		t.Fatal(err)
	}
	if response.ServerRevision != 1 || response.Results[0].Action != "created" {
		t.Fatalf("global push=%+v", response)
	}
	missing, err := Push(ctx, store, "not-present", PushSource{ClientID: strPtr("source-client")}, []PushItem{{LocalMemoryID: strPtr("local")}})
	if err != nil {
		t.Fatal(err)
	}
	if missing.ServerRevision != 0 || missing.Results[0].Action != "rejected" || missing.Results[0].ClientID == nil || *missing.Results[0].ClientID != "source-client" {
		t.Fatalf("missing project response=%+v", missing)
	}
}

func TestGatewayMemoryPushPreservesLegacyTypesInGlobalScope(t *testing.T) {
	ctx := t.Context()
	store, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "gateway-memory-global-types.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	types := []string{"user", "feedback", "project", "reference", "global", "preference", "user_preference"}
	items := make([]PushItem, 0, len(types))
	for i, memoryType := range types {
		content := fmt.Sprintf("global record %d", i)
		items = append(items, PushItem{Content: &content, MemoryType: &memoryType})
	}
	response, err := Push(ctx, store, GlobalScopeIdent, PushSource{}, items)
	if err != nil || response == nil || len(response.Results) != len(types) {
		t.Fatalf("global push response=%+v err=%v", response, err)
	}
	for i, result := range response.Results {
		if result.Action != "created" || result.Error != nil {
			t.Fatalf("global type %q was not accepted: %+v", types[i], result)
		}
	}

	if err := store.InsertProject(ctx, storage.Project{Ident: "types-project", ChannelName: "types-project", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	for _, memoryType := range []string{"global", "preference", "user_preference"} {
		content := "reserved project type " + memoryType
		projectResponse, pushErr := Push(ctx, store, "types-project", PushSource{}, []PushItem{{Content: &content, MemoryType: &memoryType}})
		if pushErr != nil || projectResponse.Results[0].Action != "rejected" {
			t.Fatalf("project accepted reserved type %q: response=%+v err=%v", memoryType, projectResponse, pushErr)
		}
	}
}

func TestGatewayMemoryPushAcceptsBooleanAndObjectTombstones(t *testing.T) {
	for _, fixture := range []struct {
		body    string
		deleted bool
	}{
		{`{"tombstone":true}`, true},
		{`{"tombstone":{"deleted":true,"deleted_at":123,"reason":"forget"}}`, true},
		{`{"tombstone":false}`, false},
		{`{}`, false},
	} {
		var item PushItem
		if err := json.Unmarshal([]byte(fixture.body), &item); err != nil || item.tombstoneRequested() != fixture.deleted {
			t.Fatalf("tombstone %s decoded=%+v err=%v", fixture.body, item, err)
		}
	}
}

func TestGatewayMemoryPushRejectsMalformedOKFBatchWithoutWrites(t *testing.T) {
	ctx := context.Background()
	store, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "gateway-memory-invalid-okf.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "okf-invalid", ChannelName: "internal", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("a", 64)
	base := map[string]any{"version": 1, "format": "okf-markdown", "revision": uint64(1), "semantic_hash": hash, "document": "# Fixture"}
	bad := make([]map[string]any, 0)
	add := func(mutate func(map[string]any)) {
		item := make(map[string]any, len(base)+1)
		for key, value := range base {
			item[key] = value
		}
		mutate(item)
		bad = append(bad, item)
	}
	add(func(v map[string]any) { v["version"] = 2 })
	add(func(v map[string]any) { v["version"] = "1" })
	add(func(v map[string]any) { v["format"] = "executable" })
	add(func(v map[string]any) { v["revision"] = 0 })
	add(func(v map[string]any) { v["revision"] = 1.5 })
	add(func(v map[string]any) { v["semantic_hash"] = "invalid" })
	add(func(v map[string]any) { v["document"] = []string{} })
	add(func(v map[string]any) { v["document"] = "nul\x00text" })
	add(func(v map[string]any) { v["document"] = strings.Repeat("x", (512<<10)+1) })
	add(func(v map[string]any) { delete(v, "document") })
	add(func(v map[string]any) { v["extension"] = strings.Repeat("x", 1<<20) })
	wide := make([]bool, 16384)
	add(func(v map[string]any) { v["extension"] = wide })
	deep := []byte("null")
	for range 16 {
		deep = append(append([]byte{'['}, deep...), ']')
	}
	add(func(v map[string]any) { v["extension"] = json.RawMessage(deep) })
	items := make([]PushItem, 0, len(bad)+4)
	for i, envelope := range bad {
		raw, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, PushItem{LocalMemoryID: strPtr(fmt.Sprintf("invalid-%d", i)), Content: strPtr("fixture"), MemoryType: strPtr("project"), ConceptHash: &hash, OKF: raw})
	}
	validEnvelope, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	items = append(items,
		PushItem{LocalMemoryID: strPtr("wrong-concept"), Content: strPtr("fixture"), MemoryType: strPtr("project"), ConceptHash: strPtr(strings.Repeat("b", 64)), OKF: validEnvelope},
		PushItem{LocalMemoryID: strPtr("wrong-root"), Content: strPtr("fixture"), MemoryType: strPtr("project"), OKF: json.RawMessage(`[]`)},
		PushItem{LocalMemoryID: strPtr("wrong-scope"), Content: strPtr("fixture"), MemoryType: strPtr("project"), Scope: strPtr("global"), ConceptHash: &hash, OKF: validEnvelope},
		PushItem{LocalMemoryID: strPtr("working-context"), Content: strPtr("fixture"), MemoryType: strPtr("working_context"), ConceptHash: &hash, OKF: validEnvelope},
	)
	response, err := Push(ctx, store, "okf-invalid", PushSource{ClientID: strPtr("client")}, items)
	if err != nil {
		t.Fatal(err)
	}
	if response.ServerRevision != 0 || len(response.Results) != len(items) {
		t.Fatalf("rejected batch response=%+v", response)
	}
	for i, result := range response.Results {
		if result.Action != "rejected" {
			t.Errorf("item %d accepted: %+v", i, result)
		}
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for i := range bad {
			id, err := tx.LinkedMemoryID(ctx, "okf-invalid", "client", fmt.Sprintf("invalid-%d", i))
			if err != nil {
				return err
			}
			if id != "" {
				t.Errorf("rejected item has client link %s", id)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func strPtr(value string) *string { return &value }
func int64Ptr(value int64) *int64 { return &value }
func TestGatewayMemoryPushTreatsBlankItemProjectAsOmitted(t *testing.T) {
	ctx := context.Background()
	store, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "memory-push-project.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.InsertProject(ctx, storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	blankProject, foreignProject := "  ", "beta"
	content, memoryType := "fixture memory", "project"
	response, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{
		{ProjectIdent: &blankProject, Content: &content, MemoryType: &memoryType},
		{ProjectIdent: &foreignProject, Content: &content, MemoryType: &memoryType},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Results) != 2 || response.Results[0].GatewayMemoryID == nil || response.Results[1].Action != "rejected" || response.ServerRevision != 1 {
		t.Fatalf("blank project should permit one write, foreign project should reject: %+v", response)
	}
}

func TestGatewayMemoryOKFRequiresExactUnsignedIntegers(t *testing.T) {
	for _, tc := range []struct {
		name, version, revision string
		valid                   bool
	}{
		{"max unsigned revision", "1", "18446744073709551615", true},
		{"overflowing revision", "1", "18446744073709551616", false},
		{"decimal revision", "1", "1.0", false},
		{"exponent revision", "1", "1e0", false},
		{"zero revision", "1", "0", false},
		{"negative revision", "1", "-1", false},
		{"decimal version", "1.0", "1", false},
		{"unsupported version", "2", "1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			envelope := `{"version":` + tc.version + `,"revision":` + tc.revision +
				`,"format":"okf-markdown","semantic_hash":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","document":"# Fixture"}`
			err := validateGatewayMemoryOKF(PushItem{OKF: []byte(envelope)})
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t, got %v", tc.valid, err)
			}
		})
	}
	null := PushItem{OKF: []byte(`null`)}
	if err := validateGatewayMemoryOKF(null); err != nil || null.okfPresent() {
		t.Fatalf("explicit null should behave as an absent optional envelope: %v", err)
	}
}

func TestPushConcurrentBatchesKeepDistinctRevisions(t *testing.T) {
	ctx := context.Background()
	store, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "concurrent.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "p", ChannelName: "p", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	const count = 12
	results := make(chan error, count)
	for i := range count {
		go func() {
			value := fmt.Sprintf("memory-%d", i)
			_, err := Push(ctx, store, "p", PushSource{}, []PushItem{{Content: &value, MemoryType: strPtr("project")}})
			results <- err
		}()
	}
	for range count {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	pulled, err := Pull(ctx, store, "p", PullRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if pulled.ServerRevision != count || len(pulled.Memories) != count {
		t.Fatalf("concurrent revision = %d, records = %d", pulled.ServerRevision, len(pulled.Memories))
	}
	for i, record := range pulled.Memories {
		if record.ServerRevision != int64(i+1) {
			t.Fatalf("record %d revision = %d", i, record.ServerRevision)
		}
	}
}

func TestExplicitDeletePhysicallyPurgesMarkedMemory(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	source := PushSource{ClientID: strPtr("fixture-client")}
	body, typ, local := "retained body", "user", "fixture-local"
	created, err := Push(ctx, store, "alpha", source, []PushItem{{Content: &body, MemoryType: &typ, LocalMemoryID: &local}})
	if err != nil || created.Results[0].GatewayMemoryID == nil {
		t.Fatalf("create=%+v err=%v", created, err)
	}
	id, base := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		indexed, err := tx.ReplaceMemorySearch(ctx, "alpha", storage.GatewayMemorySearchDocument{MemoryID: id, ServerRevision: base, ProjectionVersion: 1, ModelIdentity: "fixture", Dimension: 1, Vector: []byte{1}}, []storage.GatewayMemorySearchSegment{{Ordinal: 0, Searchable: "fixtureterm"}})
		if err != nil || !indexed {
			return fmt.Errorf("index=%v err=%v", indexed, err)
		}
		if _, err := tx.IncrementMemoryAccess(ctx, "alpha", id); err != nil {
			return err
		}
		row, found, err := tx.Memory(ctx, "alpha", id)
		if err != nil || !found {
			return fmt.Errorf("seed found=%v err=%v", found, err)
		}
		marked := int64(100)
		row.TombstonedAt = &marked
		return tx.UpdateMemoryState(ctx, row)
	}); err != nil {
		t.Fatal(err)
	}
	stale := base - 1
	item := PushItem{GatewayMemoryID: &id, LocalMemoryID: &local, BaseRevision: &stale, Deleted: true}
	result, err := Push(ctx, store, "alpha", source, []PushItem{item})
	if err != nil || result.Results[0].Action != "conflict" || result.ServerRevision != base {
		t.Fatalf("stale=%+v err=%v", result, err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		row, found, err := tx.Memory(ctx, "alpha", id)
		if err != nil || !found || row.TombstonedAt == nil || row.Content != body {
			return fmt.Errorf("stale altered row=%+v found=%v err=%v", row, found, err)
		}
		link, err := tx.LinkedMemoryID(ctx, "alpha", *source.ClientID, local)
		if err != nil || link != id {
			return fmt.Errorf("stale altered link=%q err=%v", link, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	item.BaseRevision = &base
	result, err = Push(ctx, store, "alpha", source, []PushItem{item})
	if err != nil || result.Results[0].Action != "tombstoned" || result.ServerRevision != base+1 {
		t.Fatalf("delete=%+v err=%v", result, err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		_, found, err := tx.Memory(ctx, "alpha", id)
		if err != nil || found {
			return fmt.Errorf("row remains found=%v err=%v", found, err)
		}
		link, err := tx.LinkedMemoryID(ctx, "alpha", *source.ClientID, local)
		if err != nil || link != "" {
			return fmt.Errorf("link remains=%q err=%v", link, err)
		}
		_, found, err = tx.MemoryAccess(ctx, "alpha", id)
		if err != nil || found {
			return fmt.Errorf("access remains found=%v err=%v", found, err)
		}
		hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "fixtureterm", 1, "fixture", 10)
		if err != nil || len(hits) != 0 {
			return fmt.Errorf("search remains hits=%v err=%v", hits, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	retry, err := Push(ctx, store, "alpha", source, []PushItem{item})
	if err != nil || retry.Results[0].Action != "tombstoned" || retry.ServerRevision != base+1 {
		t.Fatalf("retry=%+v err=%v", retry, err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		clock, err := tx.Revision(ctx, "alpha")
		if err != nil || clock != base+1 {
			return fmt.Errorf("retry changed clock=%d err=%v", clock, err)
		}
		link, err := tx.LinkedMemoryID(ctx, "alpha", *source.ClientID, local)
		if err != nil || link != "" {
			return fmt.Errorf("retry created link=%q err=%v", link, err)
		}
		// Reuse the ID only inside this disposable fixture: orphaned search data
		// would otherwise become visible again when its foreign key matches.
		record := storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: base + 2, Content: "fresh", MemoryType: "user", Tags: []string{}, ContentHash: memoryHash("fresh")}
		if err := tx.InsertMemory(ctx, record); err != nil {
			return err
		}
		access, found, err := tx.MemoryAccess(ctx, "alpha", id)
		if err != nil || !found || access.Count != 0 || access.BaselineKnown {
			return fmt.Errorf("orphaned access=%+v found=%v err=%v", access, found, err)
		}
		rows, err := tx.SearchCorpus(ctx, []string{"alpha"}, "", 10)
		if err != nil || len(rows) != 1 || rows[0].Document != nil {
			return fmt.Errorf("orphaned search document=%+v err=%v", rows, err)
		}
		hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "fixtureterm", 1, "fixture", 10)
		if err != nil || len(hits) != 0 {
			return fmt.Errorf("orphaned search terms=%v err=%v", hits, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
