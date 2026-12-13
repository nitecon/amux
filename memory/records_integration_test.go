package memory_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestCurrentMemoryCRUDPagesConflictsAndDeletes(t *testing.T) {
	ctx := t.Context()
	store, client, host := currentMemoryGateway(t, "records")
	if err := store.InsertProject(ctx, storage.Project{Ident: "records", ChannelName: "records", RoomID: "records", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	const count = 501
	for start := 0; start < count; start += memory.PushBatchLimit {
		end := min(start+memory.PushBatchLimit, count)
		items := make([]memory.PushItem, 0, end-start)
		for index := start; index < end; index++ {
			content, memoryType := fmt.Sprintf("fixture memory %04d", index), "user"
			tags := []string{"fixture"}
			items = append(items, memory.PushItem{Content: &content, MemoryType: &memoryType, Tags: &tags})
		}
		response, err := client.PushMemories(ctx, "records", items)
		if err != nil || response == nil || len(response.Results) != len(items) {
			t.Fatalf("seed memories %d:%d: response=%+v err=%v", start, end, response, err)
		}
		for index, result := range response.Results {
			if result.Action != "created" {
				t.Fatalf("seed result %d = %+v", index, result)
			}
		}
	}

	content, memoryType := "keep the current gateway route", "reference"
	tags := []string{"gateway", "revision"}
	provenance := json.RawMessage(`{"source":"native-cli"}`)
	source := memory.PushSource{AgentID: stringPointer("fixture-agent"), Hostname: stringPointer("fixture-host"), ClientID: stringPointer("fixture-client"), ClientVersion: stringPointer("1.0")}
	createdResponse, err := client.PushMemoriesWithSource(ctx, "records", source, []memory.PushItem{{Content: &content, MemoryType: &memoryType, Tags: &tags, Provenance: provenance}})
	if err != nil || createdResponse == nil || len(createdResponse.Results) != 1 || createdResponse.Results[0].Action != "created" || createdResponse.Results[0].GatewayMemoryID == nil || createdResponse.Results[0].ServerRevision == nil {
		t.Fatalf("store current record=%+v err=%v", createdResponse, err)
	}
	created := createdResponse.Results[0]
	id := *created.GatewayMemoryID

	all, err := memory.CurrentRecords(ctx, client, "records")
	if err != nil || len(all) != count+1 {
		t.Fatalf("current record pagination found=%d err=%v, want %d", len(all), err, count+1)
	}
	current, err := memory.CurrentRecord(ctx, client, "records", id)
	if err != nil || current.ID != id || current.ServerRevision != *created.ServerRevision || current.Content != content {
		t.Fatalf("get record beyond first page=%+v err=%v", current, err)
	}

	interleaved := &racingMemoryTransport{RecordTransport: client, client: client, project: "records", targetID: id}
	replacement := "my stale replacement"
	conflicted, err := memory.UpdateCurrent(ctx, interleaved, "records", id, &replacement, nil, nil)
	if !errors.Is(err, memory.ErrRecordConflict) || conflicted.Action != "conflict" || conflicted.Conflict == nil {
		t.Fatalf("stale update result=%+v err=%v", conflicted, err)
	}
	if !interleaved.raced {
		t.Fatal("fixture did not commit the competing update between the read and write")
	}

	twinning, err := memory.CurrentRecord(ctx, client, "records", id)
	if err != nil || twinning.Content != "concurrent replacement" {
		t.Fatalf("conflict overwrote concurrent content: record=%+v err=%v", twinning, err)
	}
	updatedContent := "final current route"
	updated, err := memory.UpdateCurrent(ctx, client, "records", id, &updatedContent, nil, nil)
	if err != nil || updated.Action != "updated" {
		t.Fatalf("revision-aware update=%+v err=%v", updated, err)
	}
	updatedRecord, err := memory.CurrentRecord(ctx, client, "records", id)
	provenanceAfter, provenanceErr := json.Marshal(updatedRecord.Provenance)
	if err != nil || provenanceErr != nil || updatedRecord.Content != updatedContent || updatedRecord.MemoryType != memoryType || fmt.Sprint(updatedRecord.Tags) != fmt.Sprint(tags) || updatedRecord.SourceAgentID == nil || *updatedRecord.SourceAgentID != "user" || updatedRecord.SourceClient == nil || *updatedRecord.SourceClient != *source.ClientID || string(provenanceAfter) != string(provenance) {
		t.Fatalf("update failed to preserve omitted metadata: record=%+v err=%v", updatedRecord, err)
	}

	forgotten, err := memory.ForgetCurrent(ctx, client, "records", id)
	if err != nil || forgotten.Action != "tombstoned" || forgotten.ServerRevision == nil {
		t.Fatalf("forget result=%+v err=%v", forgotten, err)
	}
	if _, err := memory.CurrentRecord(ctx, client, "records", id); !errors.Is(err, memory.ErrRecordNotFound) {
		t.Fatalf("forgotten record lookup err=%v, want not found", err)
	}
	active, err := memory.CurrentRecords(ctx, client, "records")
	if err != nil || len(active) != count {
		t.Fatalf("active record list count=%d err=%v, want %d", len(active), err, count)
	}
	since := int64(0)
	pageSize := uint64(500)
	var seenTombstone bool
	for {
		page, err := client.PullMemories(ctx, "records", memory.PullRequest{SinceRevision: &since, PageSize: &pageSize, IncludeTombstones: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, tombstone := range page.Tombstones {
			if tombstone.GatewayMemoryID == id {
				seenTombstone = true
			}
		}
		if !page.HasMore {
			break
		}
		if page.NextSinceRevision <= since {
			t.Fatalf("tombstone page did not advance: %+v", page)
		}
		since = page.NextSinceRevision
	}
	if seenTombstone {
		t.Fatal("gateway retained the forgotten record as a tombstone")
	}
	missing, err := client.PullMemories(ctx, "records", memory.PullRequest{Known: []memory.KnownRevision{{GatewayMemoryID: id}}})
	if err != nil || len(missing.MissingIDs) != 1 || missing.MissingIDs[0] != id {
		t.Fatalf("missing scope acknowledgment=%+v err=%v", missing, err)
	}
	if err := store.InsertProject(ctx, storage.Project{Ident: "other", ChannelName: "other", RoomID: "other", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	foreignContent, foreignType := "record in another project", "user"
	foreign, err := client.PushMemories(ctx, "other", []memory.PushItem{{Content: &foreignContent, MemoryType: &foreignType}})
	if err != nil || foreign == nil || len(foreign.Results) != 1 || foreign.Results[0].GatewayMemoryID == nil {
		t.Fatalf("create another-project record: response=%+v err=%v", foreign, err)
	}
	if _, err := memory.CurrentRecord(ctx, client, "records", *foreign.Results[0].GatewayMemoryID); !errors.Is(err, memory.ErrRecordNotFound) {
		t.Fatalf("foreign project UUID lookup err=%v, want not found in selected project", err)
	}
	wrongCredential, err := gatewayclient.New(host.URL, "wrong-credential", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, err = memory.CurrentRecords(ctx, wrongCredential, "records")
	var credentialErr *gatewayclient.HTTPError
	if !errors.As(err, &credentialErr) || credentialErr.Status != 401 {
		t.Fatalf("bad gateway credential error=%v, want HTTP 401", err)
	}

	_, err = memory.CurrentRecords(ctx, client, "not-authorized")
	var httpErr *gatewayclient.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 404 {
		t.Fatalf("missing project access error=%v, want gateway HTTP 404", err)
	}
}

func TestCurrentRecordsCoalescesMutationsBetweenPages(t *testing.T) {
	ctx := t.Context()
	store, client, _ := currentMemoryGateway(t, "interleaved")
	if err := store.InsertProject(ctx, storage.Project{Ident: "interleaved", ChannelName: "interleaved", RoomID: "interleaved", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	const count = 501
	var ids []string
	for start := 0; start < count; start += memory.PushBatchLimit {
		end := min(start+memory.PushBatchLimit, count)
		items := make([]memory.PushItem, 0, end-start)
		for index := start; index < end; index++ {
			content, memoryType := fmt.Sprintf("interleaved memory %04d", index), "user"
			items = append(items, memory.PushItem{Content: &content, MemoryType: &memoryType})
		}
		response, err := client.PushMemories(ctx, "interleaved", items)
		if err != nil || response == nil || len(response.Results) != len(items) {
			t.Fatalf("seed memories %d:%d: response=%+v err=%v", start, end, response, err)
		}
		for _, result := range response.Results {
			if result.Action != "created" || result.GatewayMemoryID == nil {
				t.Fatalf("seed result=%+v", result)
			}
			ids = append(ids, *result.GatewayMemoryID)
		}
	}
	interleaved := &interleavedListTransport{
		RecordTransport: client, client: client, project: "interleaved",
		updateID: ids[0], tombstoneID: ids[1],
	}
	records, err := memory.CurrentRecords(ctx, interleaved, "interleaved")
	if err != nil {
		t.Fatal(err)
	}
	if !interleaved.raced {
		t.Fatal("fixture did not mutate rows between the first and second pages")
	}
	wantCount := count - 1
	if len(records) != wantCount {
		t.Fatalf("current records=%d, want %d after one tombstone", len(records), wantCount)
	}
	for i := 1; i < len(records); i++ {
		if records[i-1].ID >= records[i].ID {
			t.Fatalf("records are not unique and deterministically ordered: %q >= %q", records[i-1].ID, records[i].ID)
		}
	}
	var updated, tombstoned bool
	for _, record := range records {
		if record.ID == ids[0] {
			updated = record.Content == "interleaved updated after page one" && record.ServerRevision > 500
		}
		if record.ID == ids[1] {
			tombstoned = true
		}
	}
	if !updated || tombstoned {
		t.Fatalf("coalescing lost latest live row or retained later tombstone: updated=%v tombstoned=%v", updated, tombstoned)
	}
}

func TestCurrentMemoryUpdateRewritesSyncedDocument(t *testing.T) {
	ctx := t.Context()
	store, client, _ := currentMemoryGateway(t, "documents")
	if err := store.InsertProject(ctx, storage.Project{Ident: "documents", ChannelName: "documents", RoomID: "documents", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	// A sync client stored this document; it has no native source snapshot.
	content, memoryType := "current concise content", "reference"
	conceptHash := strings.Repeat("a", 64)
	okf, err := json.Marshal(map[string]any{
		"version": 1, "format": "okf-markdown", "revision": 3,
		"semantic_hash": conceptHash, "document": "---\ntype: Runbook\ntitle: Route\n---\nOriginal document.\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := client.PushMemories(ctx, "documents", []memory.PushItem{{
		Content: &content, MemoryType: &memoryType, ConceptHash: &conceptHash, OKF: okf,
	}})
	if err != nil || created == nil || len(created.Results) != 1 || created.Results[0].Action != "created" {
		t.Fatalf("create document-backed memory=%+v err=%v", created, err)
	}
	id := *created.Results[0].GatewayMemoryID
	before, err := memory.CurrentRecord(ctx, client, "documents", id)
	if err != nil {
		t.Fatal(err)
	}
	noOp, err := memory.UpdateCurrent(ctx, client, "documents", id, &content, &memoryType, nil)
	if err != nil || noOp.Action != "unchanged" || noOp.ServerRevision == nil || *noOp.ServerRevision != before.ServerRevision {
		t.Fatalf("document-backed no-op=%+v err=%v", noOp, err)
	}
	newContent, newType, newTags := "updated concise content", "project", []string{"replacement"}
	steps := []struct {
		name    string
		gateway memory.RecordTransport
		content *string
		typ     *string
		tags    *[]string
	}{
		{"tags", client, nil, nil, &newTags},
		{"type", client, nil, &newType, nil},
		{"content", client, &newContent, nil, nil},
	}
	for i, step := range steps {
		result, err := memory.UpdateCurrent(ctx, step.gateway, "documents", id, step.content, step.typ, step.tags)
		if err != nil || result.Action != "updated" || result.ServerRevision == nil || *result.ServerRevision != before.ServerRevision+int64(i)+1 {
			t.Fatalf("%s update=%+v err=%v", step.name, result, err)
		}
	}
	current, err := memory.CurrentRecord(ctx, client, "documents", id)
	if err != nil || current.Content != newContent || current.MemoryType != newType || !slices.Equal(current.Tags, newTags) {
		t.Fatalf("updated record=%+v err=%v", current, err)
	}
	if current.ID != before.ID || current.ProjectIdent != before.ProjectIdent || current.CreatedAt != before.CreatedAt || current.ConceptHash == nil || *current.ConceptHash == conceptHash {
		t.Fatalf("identity or document hash wrong: before=%+v after=%+v", before, current)
	}
	document, err := memory.CurrentOKFDocument(ctx, client, "documents", id)
	if err != nil || !strings.Contains(document, "title: Route") || !strings.Contains(document, "type: Agent Memory/project") || !strings.Contains(document, "- replacement") || !strings.HasSuffix(document, newContent) {
		t.Fatalf("stored document=%q err=%v", document, err)
	}
	if !strings.Contains(document, "revision: 6") {
		t.Fatalf("semantic revision did not advance once per update: %q", document)
	}
	malformed := &invalidEnvelopeTransport{RecordTransport: client}
	if document, err := memory.CurrentOKFDocument(ctx, malformed, "documents", id); err == nil || document != "" {
		t.Fatalf("invalid stored envelope returned document=%q err=%v", document, err)
	}
	// A record read without its document is still updated consistently.
	finalContent := "content written without a readable document"
	if result, err := memory.UpdateCurrent(ctx, &incompleteDocumentTransport{RecordTransport: client}, "documents", id, &finalContent, nil, nil); err != nil || result.Action != "updated" {
		t.Fatalf("update without document=%+v err=%v", result, err)
	}
	if document, err := memory.CurrentOKFDocument(ctx, client, "documents", id); err != nil || !strings.HasSuffix(document, finalContent) {
		t.Fatalf("document after update without document=%q err=%v", document, err)
	}
}

type invalidEnvelopeTransport struct{ memory.RecordTransport }

type incompleteDocumentTransport struct{ memory.RecordTransport }

func (t *incompleteDocumentTransport) PullMemories(ctx context.Context, project string, req memory.PullRequest) (*memory.PullResponse, error) {
	page, err := t.RecordTransport.PullMemories(ctx, project, req)
	if err == nil && page != nil {
		for i := range page.Memories {
			page.Memories[i].OKF = nil
		}
	}
	return page, err
}

func (t *invalidEnvelopeTransport) PullMemories(ctx context.Context, project string, req memory.PullRequest) (*memory.PullResponse, error) {
	page, err := t.RecordTransport.PullMemories(ctx, project, req)
	if err == nil && page != nil && len(page.Memories) > 0 {
		page.Memories[0].ConceptHash = stringPointer(strings.Repeat("b", 64))
	}
	return page, err
}

func TestCurrentRecordRequiresCanonicalUUID(t *testing.T) {
	if _, err := memory.CurrentRecord(t.Context(), nil, "records", "not-a-uuid"); err == nil || err.Error() != "memory ID must be a canonical UUID" {
		t.Fatalf("invalid ID error=%v", err)
	}
}

func TestStoreCurrentDefaultsToUserInGlobalScope(t *testing.T) {
	_, client, _ := currentMemoryGateway(t, "global-store")
	content := "global user memory"
	result, err := memory.StoreCurrent(t.Context(), client, memory.GlobalScopeIdent, memory.StoreRequest{Content: content})
	if err != nil || result.Action != "created" || result.GatewayMemoryID == nil {
		t.Fatalf("global default store result=%+v err=%v", result, err)
	}
	current, err := memory.CurrentRecord(t.Context(), client, memory.GlobalScopeIdent, *result.GatewayMemoryID)
	if err != nil || current.MemoryType != "user" || current.Content != content {
		t.Fatalf("global current record=%+v err=%v", current, err)
	}
}

func currentMemoryGateway(t *testing.T, key string) (*storage.Store, *gatewayclient.Client, *httptest.Server) {
	t.Helper()
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-records.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	handler, err := gateway.NewHandler(store, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	})
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	client, err := gatewayclient.New(host.URL, key, host.Client())
	if err != nil {
		t.Fatal(err)
	}
	return store, client, host
}

func stringPointer(value string) *string { return &value }

type racingMemoryTransport struct {
	memory.RecordTransport
	client   *gatewayclient.Client
	project  string
	targetID string
	raced    bool
}

type interleavedListTransport struct {
	memory.RecordTransport
	client      *gatewayclient.Client
	project     string
	updateID    string
	tombstoneID string
	raced       bool
}

func (t *interleavedListTransport) PullMemories(ctx context.Context, project string, request memory.PullRequest) (*memory.PullResponse, error) {
	page, err := t.RecordTransport.PullMemories(ctx, project, request)
	if err != nil || t.raced || page == nil || !page.HasMore {
		return page, err
	}
	t.raced = true
	updatedContent := "interleaved updated after page one"
	updated, err := memory.UpdateCurrent(ctx, t.client, t.project, t.updateID, &updatedContent, nil, nil)
	if err != nil || updated.Action != "updated" {
		return nil, fmt.Errorf("commit interleaved current record update: response=%+v err=%v", updated, err)
	}
	forgotten, err := memory.ForgetCurrent(ctx, t.client, t.project, t.tombstoneID)
	if err != nil || forgotten.Action != "tombstoned" {
		return nil, fmt.Errorf("commit interleaved current record tombstone: response=%+v err=%v", forgotten, err)
	}
	return page, nil
}

func (t *racingMemoryTransport) PullMemories(ctx context.Context, project string, request memory.PullRequest) (*memory.PullResponse, error) {
	page, err := t.RecordTransport.PullMemories(ctx, project, request)
	if err != nil || t.raced || page == nil {
		return page, err
	}
	for _, record := range page.Memories {
		if record.ID != t.targetID {
			continue
		}
		content, id, revision := "concurrent replacement", record.ID, record.ServerRevision
		provenance, marshalErr := json.Marshal(record.Provenance)
		if marshalErr != nil {
			return nil, marshalErr
		}
		result, pushErr := t.client.PushMemoriesWithSource(ctx, t.project, memory.PushSource{
			AgentID: record.SourceAgentID, Hostname: record.SourceHostname,
			ClientID: record.SourceClient, ClientVersion: record.SourceClientVersion,
		}, []memory.PushItem{{GatewayMemoryID: &id, BaseRevision: &revision, Content: &content, Provenance: provenance}})
		if pushErr != nil || result == nil || len(result.Results) != 1 || result.Results[0].Action != "updated" {
			return nil, fmt.Errorf("commit competing memory update: response=%+v err=%v", result, pushErr)
		}
		t.raced = true
		break
	}
	return page, nil
}

// A document stored without a native snapshot keeps its type, sources and
// links when an update rebuilds the snapshot. A document that cannot be carried
// over whole stops the update before anything is written.
func TestCurrentMemoryUpdateKeepsSyncedDocumentSourcesAndLinks(t *testing.T) {
	ctx := t.Context()
	store, client, _ := currentMemoryGateway(t, "documents")
	if err := store.InsertProject(ctx, storage.Project{Ident: "documents", ChannelName: "documents", RoomID: "documents", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	pushRevision := func(content, hash, document, revision string) storage.GatewayMemory {
		t.Helper()
		memoryType, item := "reference", memory.PushItem{Content: &content}
		item.MemoryType = &memoryType
		if document != "" {
			encoded, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			okf := json.RawMessage(`{"version":1,"format":"okf-markdown","revision":` + revision + `,"semantic_hash":"` + hash + `","document":` + string(encoded) + `}`)
			item.ConceptHash, item.OKF = &hash, okf
		}
		created, err := client.PushMemories(ctx, "documents", []memory.PushItem{item})
		if err != nil || created == nil || len(created.Results) != 1 || created.Results[0].Action != "created" {
			t.Fatalf("create memory=%+v err=%v", created, err)
		}
		record, err := memory.CurrentRecord(ctx, client, "documents", *created.Results[0].GatewayMemoryID)
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	push := func(content, hash, document string) storage.GatewayMemory {
		t.Helper()
		return pushRevision(content, hash, document, "1")
	}
	target := push("link target", "", "")
	link := "memory://project/documents/" + target.ID
	// The first source has no ID; the second claims the ID a generated key would take.
	before := push("document with sources", strings.Repeat("a", 64), "---\ntype: Runbook\ntitle: Route\nsources:\n- resource: https://a.example/guide\n- id: source-0\n  resource: https://b.example/guide\nx-agent-memory:\n  edges:\n  - target: "+link+"\n    relation: related\n  - target: memory://project/other\n    relation: derived_from\n    confidence: inferred\n    x-agent-memory-producer: curated\n    x-edge:\n      value: 7\n---\ndocument with sources")
	tags := []string{"replacement"}
	result, err := memory.UpdateCurrent(ctx, client, "documents", before.ID, nil, nil, &tags)
	if err != nil || result.Action != "updated" {
		t.Fatalf("tags-only update=%+v err=%v", result, err)
	}
	after, err := memory.CurrentRecord(ctx, client, "documents", before.ID)
	if err != nil || after.Content != before.Content || after.MemoryType != before.MemoryType || !slices.Equal(after.Tags, tags) || after.ServerRevision != before.ServerRevision+1 || after.CreatedAt != before.CreatedAt {
		t.Fatalf("after=%+v err=%v", after, err)
	}
	document, err := memory.CurrentOKFDocument(ctx, client, "documents", before.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{"type: Runbook\n", "title: Route\n", "https://a.example/guide", "https://b.example/guide", "id: source-0\n", link, "relation: related", "- replacement\n", "memory_type: reference\n",
		"target: memory://project/other\n    relation: derived_from\n    confidence: inferred\n", "x-agent-memory-producer: curated\n", "x-edge:\n      value: 7\n"} {
		if !strings.Contains(document, kept) {
			t.Fatalf("stored document lost %q:\n%s", kept, document)
		}
	}

	// A stored document that cannot be carried over, or whose revision cannot
	// be read or advanced, stops the update with nothing written.
	valid := "---\ntype: Runbook\ntitle: Kept\n---\n"
	for _, rejection := range []struct {
		name, hash, document, revision, reason string
	}{
		{"two sources claim one ID", strings.Repeat("b", 64), "---\ntype: Runbook\ntitle: Broken\nsources:\n- id: source-7\n  resource: https://a.example/guide\n- id: source-7\n  resource: https://b.example/guide\n---\n", "1", "memory okf get"},
		{"revision beyond the signed range", strings.Repeat("c", 64), valid, "9223372036854775808", "memory okf get"},
		{"revision that cannot advance", strings.Repeat("d", 64), valid, "9223372036854775807", "semantic revision overflow"},
	} {
		t.Run(rejection.name, func(t *testing.T) {
			rejected := pushRevision(rejection.name, rejection.hash, rejection.document+rejection.name, rejection.revision)
			if result, err := memory.UpdateCurrent(ctx, client, "documents", rejected.ID, nil, nil, &tags); err == nil || !strings.Contains(err.Error(), rejection.reason) {
				t.Fatalf("update=%+v err=%v", result, err)
			}
			unchanged, err := memory.CurrentRecord(ctx, client, "documents", rejected.ID)
			if err != nil || unchanged.ServerRevision != rejected.ServerRevision || unchanged.Content != rejected.Content || len(unchanged.Tags) != 0 || string(unchanged.OKF) != string(rejected.OKF) || *unchanged.ConceptHash != *rejected.ConceptHash {
				t.Fatalf("rejected update changed the record: before=%+v after=%+v err=%v", rejected, unchanged, err)
			}
		})
	}
}

// A document stored by a sync client has no native snapshot. OKF put replaces
// it, keeps the record's identity and the links the document does not own, and
// leaves a snapshot behind. A stored document that cannot be carried over stops
// the put with the recovery steps and nothing written.
func TestOKFPutReplacesSyncedDocumentWithoutSnapshot(t *testing.T) {
	ctx := t.Context()
	store, client, _ := currentMemoryGateway(t, "documents")
	if err := store.InsertProject(ctx, storage.Project{Ident: "documents", ChannelName: "documents", RoomID: "documents", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	push := func(content, hash, document string) storage.GatewayMemory {
		t.Helper()
		memoryType := "reference"
		okf, err := json.Marshal(map[string]any{"version": 1, "format": "okf-markdown", "revision": 3, "semantic_hash": hash, "document": document})
		if err != nil {
			t.Fatal(err)
		}
		created, err := client.PushMemories(ctx, "documents", []memory.PushItem{{Content: &content, MemoryType: &memoryType, ConceptHash: &hash, OKF: okf}})
		if err != nil || created == nil || len(created.Results) != 1 || created.Results[0].Action != "created" {
			t.Fatalf("create memory=%+v err=%v", created, err)
		}
		record, err := memory.CurrentRecord(ctx, client, "documents", *created.Results[0].GatewayMemoryID)
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	curated := "x-agent-memory:\n  edges:\n  - target: memory://project/other\n    relation: derived_from\n    confidence: inferred\n    x-agent-memory-producer: curated\n"
	before := push("Original document.", strings.Repeat("a", 64), "---\ntype: Runbook\ntitle: Route\n"+curated+"---\nOriginal document.")
	replacement := "---\ntype: Runbook\ntitle: Rerouted\ntags: [replacement]\nx-agent-memory:\n  memory_type: reference\n---\nReplaced document."

	stale := int64(2)
	if _, err := memory.PutOKF(ctx, client, "documents", before.ID, &stale, strings.NewReader(replacement), false); !errors.Is(err, memory.ErrRecordConflict) {
		t.Fatalf("stale semantic revision err=%v", err)
	}
	preview, err := memory.PutOKF(ctx, client, "documents", before.ID, nil, strings.NewReader(replacement), true)
	if err != nil || !preview.Changed || !preview.DryRun {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	if unchanged, err := memory.CurrentRecord(ctx, client, "documents", before.ID); err != nil || unchanged.ServerRevision != before.ServerRevision || string(unchanged.OKF) != string(before.OKF) {
		t.Fatalf("preview wrote: %+v err=%v", unchanged, err)
	}
	current := int64(3)
	result, err := memory.PutOKF(ctx, client, "documents", before.ID, &current, strings.NewReader(replacement), false)
	if err != nil || !result.Changed || result.SemanticRevision != 4 {
		t.Fatalf("put=%+v err=%v", result, err)
	}
	after, err := memory.CurrentRecord(ctx, client, "documents", before.ID)
	if err != nil || after.ID != before.ID || after.CreatedAt != before.CreatedAt || after.ServerRevision != before.ServerRevision+1 || after.Content != "Replaced document." || after.MemoryType != "reference" || !slices.Equal(after.Tags, []string{"replacement"}) {
		t.Fatalf("after=%+v err=%v", after, err)
	}
	document, err := memory.CurrentOKFDocument(ctx, client, "documents", before.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{"type: Runbook\n", "title: Rerouted\n", "revision: 4\n", "target: memory://project/other\n    relation: derived_from\n    confidence: inferred\n", "x-agent-memory-producer: curated\n"} {
		if !strings.Contains(document, kept) {
			t.Fatalf("stored document lacks %q:\n%s", kept, document)
		}
	}
	// The record now has a snapshot: the same document is a no-op, and a field
	// update continues from it.
	if again, err := memory.PutOKF(ctx, client, "documents", before.ID, nil, strings.NewReader(document), false); err != nil || again.Changed {
		t.Fatalf("second put=%+v err=%v", again, err)
	}
	tags := []string{"later"}
	if updated, err := memory.UpdateCurrent(ctx, client, "documents", before.ID, nil, nil, &tags); err != nil || updated.Action != "updated" {
		t.Fatalf("update after put=%+v err=%v", updated, err)
	}

	// Putting the stored document back unchanged still repairs the record.
	same := push("Same document.", strings.Repeat("b", 64), "---\ntype: Runbook\ntitle: Same\n---\nSame document.")
	stored, err := memory.CurrentOKFDocument(ctx, client, "documents", same.ID)
	if err != nil {
		t.Fatal(err)
	}
	if repaired, err := memory.PutOKF(ctx, client, "documents", same.ID, nil, strings.NewReader(stored), false); err != nil || !repaired.Changed || repaired.SemanticRevision != 4 {
		t.Fatalf("repair put=%+v err=%v", repaired, err)
	}
	if again, err := memory.PutOKF(ctx, client, "documents", same.ID, nil, strings.NewReader(stored), false); err != nil || again.Changed {
		t.Fatalf("put after repair=%+v err=%v", again, err)
	}

	broken := push("Broken document.", strings.Repeat("c", 64), "---\ntype: Runbook\nsources:\n- id: source-7\n  resource: https://a.example/guide\n- id: source-7\n  resource: https://b.example/guide\n---\nBroken document.")
	if result, err := memory.PutOKF(ctx, client, "documents", broken.ID, nil, strings.NewReader(replacement), false); err == nil || !strings.Contains(err.Error(), "memory forget and memory okf put") {
		t.Fatalf("unconvertible put=%+v err=%v", result, err)
	}
	if unchanged, err := memory.CurrentRecord(ctx, client, "documents", broken.ID); err != nil || unchanged.ServerRevision != broken.ServerRevision || string(unchanged.OKF) != string(broken.OKF) {
		t.Fatalf("rejected put changed the record: %+v err=%v", unchanged, err)
	}
}
