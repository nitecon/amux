package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryMigrationCLIReviewApplyRetryAndConflict(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	sourcePath, mappingPath, projectID, globalID, sourceHash := migrationCLIFixture(t, root)
	backupPath := filepath.Join(root, "rollback", "legacy.sqlite")
	sourceBefore, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}

	// Preview has no configuration or credentials and must not contact a gateway.
	previewHome := filepath.Join(root, "preview-home")
	if err := os.MkdirAll(previewHome, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", previewHome)
	t.Setenv("USERPROFILE", previewHome)
	t.Setenv("AMUX_MEMORY_MIGRATE_TEST_KEY", "")
	preview, err := runMemoryCLI(ctx, "--migrate", "memory", "--source", sourcePath, "--mapping", mappingPath)
	if err != nil {
		t.Fatalf("offline preview: %v output=%s", err, preview)
	}
	var previewResult struct {
		Plan struct {
			SourceSHA256 string `json:"source_sha256"`
			Count        int    `json:"count"`
			Scopes       []struct {
				Project string `json:"project_ident"`
				Count   int    `json:"count"`
				Records []struct {
					ID   string `json:"legacy_id"`
					Mode string `json:"mode"`
				} `json:"records"`
			} `json:"scopes"`
		} `json:"plan"`
		CleanupReady bool `json:"cleanup_ready"`
	}
	if err := json.Unmarshal([]byte(preview), &previewResult); err != nil {
		t.Fatalf("preview JSON=%q: %v", preview, err)
	}
	if previewResult.Plan.SourceSHA256 != sourceHash || previewResult.Plan.Count != 2 || previewResult.CleanupReady || len(previewResult.Plan.Scopes) != 2 {
		t.Fatalf("preview summary=%+v output=%s", previewResult, preview)
	}
	if previewResult.Plan.Scopes[0].Project != memory.GlobalScopeIdent || previewResult.Plan.Scopes[0].Count != 1 || len(previewResult.Plan.Scopes[0].Records) != 1 || previewResult.Plan.Scopes[0].Records[0].ID != globalID || previewResult.Plan.Scopes[1].Project != "stable-project" || previewResult.Plan.Scopes[1].Count != 1 || len(previewResult.Plan.Scopes[1].Records) != 1 || previewResult.Plan.Scopes[1].Records[0].ID != projectID {
		t.Fatalf("preview mappings=%+v output=%s", previewResult.Plan.Scopes, preview)
	}
	if strings.Contains(preview, "private structured body") || strings.Contains(preview, "private plain body") {
		t.Fatalf("preview leaked source memory content: %s", preview)
	}

	store, err := storage.Open(ctx, filepath.Join(root, "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "stable-project", ChannelName: "fixture", RoomID: "fixture", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "migration-test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var requests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()

	applyHome := filepath.Join(root, "apply-home")
	if err := os.MkdirAll(applyHome, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", applyHome)
	t.Setenv("USERPROFILE", applyHome)
	t.Setenv("AMUX_MEMORY_MIGRATE_TEST_KEY", "migration-test-key")
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_MIGRATE_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatalf("preview contacted gateway: %d requests", requests.Load())
	}

	args := []string{"--migrate", "memory", "--source", sourcePath, "--mapping", mappingPath, "--backup", backupPath, "--apply"}
	output, err := runMemoryCLI(ctx, "--migrate", "memory", "--source", sourcePath, "--mapping", mappingPath, "--apply")
	if err == nil || !strings.Contains(err.Error(), "--backup") {
		t.Fatalf("apply without backup path output=%q err=%v", output, err)
	}

	output, err = runMemoryCLI(ctx, args...)
	if err != nil {
		t.Fatalf("first apply: %v output=%s", err, output)
	}
	assertMigrationApplyOutput(t, output, sourceHash, backupPath, []string{"created", "created"}, []bool{true, true})
	backup, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	backupSum := sha256.Sum256(backup)
	if hex.EncodeToString(backupSum[:]) != sourceHash {
		t.Fatalf("backup digest=%x want=%s", backupSum, sourceHash)
	}
	if after, err := os.ReadFile(sourcePath); err != nil || string(after) != string(sourceBefore) {
		t.Fatalf("source changed after import: %v", err)
	}

	api, err := client.New(host.URL, "migration-test-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	projectRecord, err := memory.CurrentRecord(ctx, api, "stable-project", projectID)
	if err != nil || projectRecord.Content != "private structured body" || projectRecord.MemoryType != "reference" || len(projectRecord.Tags) != 1 || projectRecord.Tags[0] != "reference" || projectRecord.ServerRevision != 1 || projectRecord.ConceptHash == nil {
		t.Fatalf("project imported record=%+v err=%v", projectRecord, err)
	}
	if !strings.Contains(string(projectRecord.OKF), "project: stable-project") || strings.Contains(string(projectRecord.OKF), "old-project") {
		t.Fatalf("project snapshot scope was not mapped: %s", projectRecord.OKF)
	}
	provenanceBytes, err := json.Marshal(projectRecord.Provenance)
	if err != nil {
		t.Fatal(err)
	}
	var provenance map[string]json.RawMessage
	if err := json.Unmarshal(provenanceBytes, &provenance); err != nil {
		t.Fatal(err)
	}
	var importReceipt struct {
		Kind    string `json:"kind"`
		Sources map[string]struct {
			SourceSHA256 string `json:"source_sha256"`
			LegacyID     string `json:"legacy_id"`
			SnapshotJSON string `json:"snapshot_json"`
			SemanticHash string `json:"semantic_hash"`
			Revision     int64  `json:"gateway_revision"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(provenance["_amux_legacy_import"], &importReceipt); err != nil {
		t.Fatal(err)
	}
	stamp := importReceipt.Sources["fixture-install:"+projectID]
	if importReceipt.Kind != "agent-memory-import-v1" || stamp.SourceSHA256 != sourceHash || stamp.LegacyID != projectID || stamp.SnapshotJSON == "" || stamp.SemanticHash != *projectRecord.ConceptHash || stamp.Revision != projectRecord.ServerRevision {
		t.Fatalf("import provenance stamp=%+v kind=%q", stamp, importReceipt.Kind)
	}
	if _, err := memory.ParseLegacySnapshot([]byte(stamp.SnapshotJSON), stamp.SemanticHash); err != nil {
		t.Fatalf("imported snapshot stamp is invalid: %v", err)
	}
	globalRecord, err := memory.CurrentRecord(ctx, api, memory.GlobalScopeIdent, globalID)
	if err != nil || globalRecord.ProjectIdent != memory.GlobalScopeIdent || globalRecord.Content != "private plain body" || len(globalRecord.OKF) != 0 {
		t.Fatalf("global plain record=%+v err=%v", globalRecord, err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		access, found, err := tx.MemoryAccess(ctx, "stable-project", projectID)
		if err != nil || !found || access.Count != 5 {
			return fmt.Errorf("structured access=%+v found=%v err=%v", access, found, err)
		}
		globalAccess, found, err := tx.MemoryAccess(ctx, memory.GlobalScopeIdent, globalID)
		if err != nil || !found || globalAccess.Count != 2 {
			return fmt.Errorf("global access=%+v found=%v err=%v", globalAccess, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	output, err = runMemoryCLI(ctx, args...)
	if err != nil {
		t.Fatalf("idempotent retry: %v output=%s", err, output)
	}
	assertMigrationApplyOutput(t, output, sourceHash, backupPath, []string{"unchanged", "unchanged"}, []bool{true, true})
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		access, _, err := tx.MemoryAccess(ctx, "stable-project", projectID)
		if err != nil || access.Count != 5 {
			return fmt.Errorf("retry duplicated access count: %+v %v", access, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	changed := "native winner"
	revision := projectRecord.ServerRevision
	if _, err := memory.Push(ctx, store, "stable-project", memory.PushSource{}, []memory.PushItem{{GatewayMemoryID: &projectID, BaseRevision: &revision, Content: &changed}}); err != nil {
		t.Fatal(err)
	}
	output, err = runMemoryCLI(ctx, args...)
	if err == nil {
		t.Fatalf("expected conflict retry failure, output=%s", output)
	}
	assertMigrationApplyOutput(t, output, sourceHash, backupPath, []string{"unchanged", "conflict"}, []bool{true, false})
	if after, err := os.ReadFile(sourcePath); err != nil || string(after) != string(sourceBefore) {
		t.Fatalf("source changed after conflict retry: %v", err)
	}
}

func assertMigrationApplyOutput(t *testing.T, output, sourceHash, backup string, actions []string, verified []bool) {
	t.Helper()
	var got struct {
		SourceSHA256 string `json:"source_sha256"`
		Backup       string `json:"backup"`
		CleanupReady bool   `json:"cleanup_ready"`
		Current      struct {
			Batches []struct {
				Verified bool `json:"verified"`
				Receipt  struct {
					Results []struct {
						Action string `json:"action"`
					} `json:"results"`
				} `json:"receipt"`
			} `json:"batches"`
		} `json:"current"`
	}
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatalf("migration result JSON=%q: %v", output, err)
	}
	if got.SourceSHA256 != sourceHash || got.Backup != backup || got.CleanupReady || len(got.Current.Batches) != len(actions) || len(verified) != len(actions) {
		t.Fatalf("migration result summary=%+v output=%s", got, output)
	}
	for i, batch := range got.Current.Batches {
		if batch.Verified != verified[i] || len(batch.Receipt.Results) != 1 || batch.Receipt.Results[0].Action != actions[i] {
			t.Fatalf("migration batch=%+v output=%s", batch, output)
		}
	}
}

func migrationCLIFixture(t *testing.T, root string) (sourcePath, mappingPath, projectID, globalID, digest string) {
	t.Helper()
	sourcePath = filepath.Join(root, "legacy-v13.sqlite")
	db, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`CREATE TABLE schema_version(version INTEGER NOT NULL)`,
		`INSERT INTO schema_version VALUES(13)`,
		`CREATE TABLE memories(id TEXT PRIMARY KEY,content TEXT NOT NULL,tags TEXT,project TEXT,memory_type TEXT,created_at TEXT,updated_at TEXT,access_count INTEGER,embedding BLOB)`,
		`CREATE TABLE memory_concepts(memory_id TEXT PRIMARY KEY,current_revision INTEGER NOT NULL)`,
		`CREATE TABLE memory_revisions(id TEXT PRIMARY KEY,memory_id TEXT NOT NULL,revision INTEGER NOT NULL,snapshot_json TEXT NOT NULL,content_hash TEXT NOT NULL,operation TEXT,actor TEXT)`,
	}
	for _, name := range []string{"memory_sources", "memory_verifications", "memory_relationships", "memory_concept_tombstones", "memory_gateway_sync", "project_gateway_sync_state", "memory_gateway_delete_queue", "gateway_sync_identity"} {
		statements = append(statements, `CREATE TABLE "`+name+`"(fixture TEXT)`)
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	projectID = "a36b4afa-be55-4436-8449-a9bb94df2372"
	globalID = "b36b4afa-be55-4436-8449-a9bb94df2372"
	snapshot := `{"body":"private structured body","content_raw":null,"tags":["reference"],"project":"old-project","agent":null,"source_file":null,"memory_type":"reference","superseded_by":null,"condenser_version":null,"okf":{"type":"Reference","title":"Fixture reference","description":null,"resource":null,"status":"stable","stale_after":null,"generated_by":null,"generated_at":null,"extensions":{},"x-agent-memory":{"id":"` + projectID + `","memory_type":"reference","project":"old-project","scope":"project"}},"sources":[],"verifications":[],"relationships":[]}`
	sum := sha256.Sum256([]byte(snapshot))
	if _, err := db.Exec(`INSERT INTO memories VALUES(?,?,?,?,?,?,?,?,?)`, projectID, "private structured body", ` ["reference"] `, "old-project", "reference", "2026-12-06T10:07:41.676557874Z", "2026-12-07T10:07:41.676557874Z", int64(5), nil); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO memory_concepts VALUES(?,?)`, projectID, int64(1)); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO memory_revisions VALUES(?,?,?,?,?,?,?)`, "legacy-revision", projectID, int64(1), snapshot, hex.EncodeToString(sum[:]), "create", nil); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO memories VALUES(?,?,?,?,?,?,?,?,?)`, globalID, "private plain body", nil, nil, "user", "2026-12-06T10:07:41Z", "2026-12-07T10:07:41Z", int64(2), nil); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	mappingPath = filepath.Join(root, "mapping.json")
	const mapping = `{"source_namespace":"fixture-install","projects":[{"source":"old-project","destination":"stable-project"},{"source":null,"destination":"__global__"}]}`
	if err := os.WriteFile(mappingPath, []byte(mapping), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	fileHash := sha256.Sum256(data)
	digest = hex.EncodeToString(fileHash[:])
	return
}
