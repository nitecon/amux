package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func TestMigrateArgumentsFailBeforeGatewayOrDesktop(t *testing.T) {
	database := filepath.Join(t.TempDir(), "gateway.db")
	if err := os.WriteFile(database, nil, 0600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "removed root migrate flag", args: []string{"--migrate", "memory"}, want: "flag provided but not defined"},
		{name: "removed root apply flag", args: []string{"--apply"}, want: "flag provided but not defined"},
		{name: "memory requires source and mapping", args: []string{"migrate", "memory"}, want: "source"},
		{name: "tools requires source and mapping", args: []string{"migrate", "tools", "--source", "unused"}, want: "mapping"},
		{name: "memory rejects positional arguments", args: []string{"migrate", "memory", "--source", "unused", "--mapping", "unused", "extra"}, want: "unexpected argument"},
		{name: "conversations requires database", args: []string{"migrate", "conversations"}, want: "database"},
		{name: "conversations rejects positional arguments", args: []string{"migrate", "conversations", "--database", database, "extra"}, want: "unexpected argument"},
		{name: "conversations routes to the importer", args: []string{"migrate", "conversations", "--database", database, "--apply"}, want: "initialize the Release B schema"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := newCommand()
			cmd.Writer, cmd.ErrWriter = io.Discard, io.Discard
			err := cmd.Run(context.Background(), append([]string{"amux"}, tt.args...))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("amux %s\n Recv: %#v\n Want error containing %#v", strings.Join(tt.args, " "), err, tt.want)
			}
		})
	}
}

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
	preview, err := runMemoryCLI(ctx, "migrate", "memory", "--source", sourcePath, "--mapping", mappingPath)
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

	args := []string{"migrate", "memory", "--source", sourcePath, "--mapping", mappingPath, "--backup", backupPath, "--apply"}
	output, err := runMemoryCLI(ctx, "migrate", "memory", "--source", sourcePath, "--mapping", mappingPath, "--apply")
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

func TestToolsMigrationCLIReviewApplyRetryAndDirtyRefusal(t *testing.T) {
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("set AMUX_INTEGRATION=1 to exercise real checkout history and retry")
	}
	root := t.TempDir()
	source := migrationToolsSource(t, filepath.Join(root, "knowledge-v2.sqlite"))
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(before)
	digest := hex.EncodeToString(sum[:])
	repo := filepath.Join(root, "checkout")
	toolsMigrationGit(t, repo, "init", "-q")
	toolsMigrationGit(t, repo, "config", "user.name", "Fixture")
	toolsMigrationGit(t, repo, "config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(repo, "existing.txt"), []byte("preserve\n"), 0600); err != nil {
		t.Fatal(err)
	}
	toolsMigrationGit(t, repo, "add", "existing.txt")
	toolsMigrationGit(t, repo, "commit", "-qm", "initial")
	initialHead := toolsMigrationGit(t, repo, "rev-parse", "HEAD")

	home := filepath.Join(root, "private-home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "missing-git-config"))

	mapping := filepath.Join(root, "mapping.json")
	if err := os.WriteFile(mapping, []byte(`{"source_namespace":"agent-tools-v2","source_project":"source-project","destination_project":"stable-project","checkout":`+mustJSON(repo)+`,"directory":"knowledge/imported"}`), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"migrate", "tools", "--source", source, "--mapping", mapping}
	preview, err := runMemoryCLI(t.Context(), args...)
	if err != nil {
		t.Fatalf("offline preview: %v output=%s", err, preview)
	}
	var plan struct {
		SourceSHA256          string         `json:"source_sha256"`
		SelectedResourceCount int            `json:"selected_resource_count"`
		RetainedVersionCount  int            `json:"retained_version_count"`
		Excluded              map[string]int `json:"excluded"`
		IntendedCommitCount   int            `json:"intended_commit_count"`
		CheckoutChecked       bool           `json:"checkout_checked"`
		CleanupReady          bool           `json:"cleanup_ready"`
	}
	if err := json.Unmarshal([]byte(preview), &plan); err != nil {
		t.Fatalf("preview JSON=%q: %v", preview, err)
	}
	if plan.SourceSHA256 != digest || plan.SelectedResourceCount != 1 || plan.RetainedVersionCount != 2 || plan.Excluded["derived_code"] != 1 || plan.IntendedCommitCount != 4 || plan.CheckoutChecked || plan.CleanupReady {
		t.Fatalf("preview summary=%+v output=%s", plan, preview)
	}
	if strings.Contains(preview, "historical private body") || strings.Contains(preview, "current private body") {
		t.Fatalf("preview leaked body content: %s", preview)
	}
	if head := toolsMigrationGit(t, repo, "rev-parse", "HEAD"); head != initialHead {
		t.Fatalf("preview changed HEAD: %s -> %s", initialHead, head)
	}
	if _, err := os.Stat(filepath.Join(repo, "knowledge")); !os.IsNotExist(err) {
		t.Fatalf("preview created destination: %v", err)
	}

	backup := filepath.Join(root, "rollback", "knowledge.sqlite")
	if output, err := runMemoryCLI(t.Context(), append(args, "--apply")...); err == nil || !strings.Contains(err.Error(), "--backup") {
		t.Fatalf("apply without backup: output=%q err=%v", output, err)
	}
	store, err := storage.Open(t.Context(), filepath.Join(root, "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "stable-project", ChannelName: "fixture", RoomID: "fixture", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	})
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	t.Setenv("AMUX_TOOLS_MIGRATE_TEST_KEY", "fixture-key")
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_TOOLS_MIGRATE_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	applyArgs := append(append([]string{}, args...), "--backup", backup, "--apply")
	output, err := runMemoryCLI(t.Context(), applyArgs...)
	if err != nil {
		t.Fatalf("apply: %v output=%s", err, output)
	}
	var result struct {
		SourceSHA256       string `json:"source_sha256"`
		Backup             string `json:"backup"`
		DestinationProject string `json:"destination_project"`
		Directory          string `json:"directory"`
		FilesImported      bool   `json:"files_imported"`
		CountsImported     bool   `json:"counts_imported"`
		CleanupReady       bool   `json:"cleanup_ready"`
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("apply JSON=%q: %v", output, err)
	}
	if result.SourceSHA256 != digest || result.Backup != backup || result.DestinationProject != "stable-project" || result.Directory != "knowledge/imported" || !result.FilesImported || !result.CountsImported || result.CleanupReady {
		t.Fatalf("apply result=%+v output=%s", result, output)
	}
	backupBytes, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	backupSum := sha256.Sum256(backupBytes)
	if hex.EncodeToString(backupSum[:]) != digest {
		t.Fatalf("backup hash=%x, want %s", backupSum, digest)
	}
	if after, err := os.ReadFile(source); err != nil || string(after) != string(before) {
		t.Fatalf("source changed during apply: %v", err)
	}
	current := filepath.Join(repo, "knowledge/imported/resources/1/current.json")
	body := filepath.Join(repo, "knowledge/imported/resources/1/body.md")
	if data, err := os.ReadFile(body); err != nil || string(data) != "current private body" {
		t.Fatalf("current body=%q %v", data, err)
	}
	currentJSON, err := os.ReadFile(current)
	if err != nil || !strings.Contains(string(currentJSON), `"active_version_id": 102`) {
		t.Fatalf("current version projection=%s %v", currentJSON, err)
	}
	historical := toolsMigrationGit(t, repo, "show", "HEAD~3:knowledge/imported/resources/1/body.md")
	if historical != "historical private body" {
		t.Fatalf("history body=%q", historical)
	}
	if status := toolsMigrationGit(t, repo, "status", "--porcelain=v1"); status != "" {
		t.Fatalf("checkout dirty after apply: %q", status)
	}
	if data, err := os.ReadFile(filepath.Join(repo, "existing.txt")); err != nil || string(data) != "preserve\n" {
		t.Fatalf("unrelated checkout file changed: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "knowledge/imported/resources/2")); !os.IsNotExist(err) {
		t.Fatalf("derived resource was imported: %v", err)
	}
	finalHead := toolsMigrationGit(t, repo, "rev-parse", "HEAD")
	commits := toolsMigrationGit(t, repo, "rev-list", "--count", "HEAD")
	if commits != "5" {
		manifest, _ := os.ReadFile(filepath.Join(repo, "knowledge/imported/manifest.json"))
		t.Fatalf("history has %s commits, want initial plus four import commits:\n%s\nmanifest=%s", commits, toolsMigrationGit(t, repo, "log", "--format=%h%x20%p%x20%s", "--reverse"), manifest)
	}

	if output, err = runMemoryCLI(t.Context(), applyArgs...); err != nil {
		t.Fatalf("idempotent retry: %v output=%s", err, output)
	}
	if head := toolsMigrationGit(t, repo, "rev-parse", "HEAD"); head != finalHead {
		t.Fatalf("retry added commits: %s -> %s", finalHead, head)
	}
	if err := os.WriteFile(body, []byte("user change\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err = runMemoryCLI(t.Context(), applyArgs...); err == nil {
		t.Fatalf("accepted dirty destination: %s", output)
	}
	if data, err := os.ReadFile(body); err != nil || string(data) != "user change\n" {
		t.Fatalf("dirty destination was overwritten: %q %v", data, err)
	}
}

func TestToolsMigrationCLIPreviewAndImportDispatch(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("AMUX_TOOLS_MIGRATE_TEST_KEY", "fixture-key")
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: "https://fixture.example", APIKeyEnv: "AMUX_TOOLS_MIGRATE_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	source := migrationToolsSource(t, filepath.Join(root, "source.sqlite"))
	checkout := filepath.Join(root, "checkout")
	mapping := filepath.Join(root, "mapping.json")
	if err := os.WriteFile(mapping, []byte(`{"source_namespace":"agent-tools-v2","source_project":"source-project","destination_project":"stable-project","checkout":`+mustJSON(checkout)+`,"directory":"knowledge/imported"}`), 0600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		args      []string
		want      string
		wantError string
		wantCalls int
	}{
		{name: "preview", want: `"intended_commit_count":4`},
		{name: "apply requires backup", args: []string{"--apply"}, wantError: "--backup"},
		{name: "apply", args: []string{"--apply", "--backup", filepath.Join(root, "backup.sqlite")}, want: `"files_imported":true`, wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			action := func(ctx context.Context, command *cli.Command) error {
				return runKnowledgeMigration(ctx, command, func(_ context.Context, gateway tools.KnowledgeImportGateway, input tools.KnowledgeSource, options tools.KnowledgeGitImport) (tools.KnowledgeImportReceipt, error) {
					calls++
					if gateway == nil || input.SHA256 == "" || options.Checkout != checkout || options.DestinationProject != "stable-project" || options.Directory != "knowledge/imported" {
						t.Errorf("invalid import arguments: gateway=%v digest=%q options=%+v", gateway != nil, input.SHA256, options)
					}
					before, err := os.ReadFile(source)
					if err != nil {
						t.Fatal(err)
					}
					backup, err := os.ReadFile(command.String("backup"))
					if err != nil || !bytes.Equal(before, backup) {
						t.Errorf("import started without a verified backup: %v", err)
					}
					return tools.KnowledgeImportReceipt{FilesImported: true}, nil
				})
			}
			var output bytes.Buffer
			command := &cli.Command{Writer: &output, ErrWriter: io.Discard, Commands: []*cli.Command{exportMigrationCommand("tools", "Import knowledge", action)}}
			args := append([]string{"migrate", "tools", "--source", source, "--mapping", mapping}, tt.args...)
			err := command.Run(t.Context(), args)
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Errorf("migration error\n Recv: %v\n Want: error containing %q", err, tt.wantError)
				}
			} else if err != nil || !strings.Contains(output.String(), tt.want) {
				t.Errorf("migration result\n Recv: %q, %v\n Want: output containing %q", output.String(), err, tt.want)
			}
			if calls != tt.wantCalls {
				t.Errorf("import calls\n Recv: %d\n Want: %d", calls, tt.wantCalls)
			}
		})
	}
}

func migrationToolsSource(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	schema := `
CREATE TABLE schema_migrations(version INTEGER,applied_at INTEGER);
CREATE TABLE resources(id INTEGER,project_id TEXT,namespace TEXT,external_id TEXT,canonical_uri TEXT,kind TEXT,title TEXT,description TEXT,origin_kind TEXT,origin_id TEXT,authority TEXT,status TEXT,stale_after TEXT,current_version_id INTEGER,created_at INTEGER,updated_at INTEGER,metadata_json TEXT);
CREATE TABLE resource_versions(id INTEGER,resource_id INTEGER,revision TEXT,source_format TEXT,media_type TEXT,body,raw_metadata TEXT,content_hash TEXT,generated_by TEXT,generated_at TEXT,indexed_at INTEGER);
CREATE TABLE content_segments(id INTEGER,resource_version_id INTEGER,ordinal INTEGER,title TEXT,heading_path TEXT,text TEXT,start_line INTEGER,end_line INTEGER,start_byte INTEGER,end_byte INTEGER,token_count INTEGER,content_hash TEXT,metadata_json TEXT);
CREATE TABLE edges(id INTEGER,src_resource_id INTEGER,dst_resource_id INTEGER,dst_ref TEXT,relation TEXT,confidence TEXT,extractor TEXT,source_resource_id INTEGER,source_version_id INTEGER,start_line INTEGER,end_line INTEGER,start_byte INTEGER,end_byte INTEGER,content_hash TEXT,metadata_json TEXT);
CREATE TABLE tags(resource_id INTEGER,tag TEXT);
CREATE TABLE provenance(id INTEGER,resource_version_id INTEGER,source_resource_id INTEGER,source_ref TEXT,author TEXT,usage_count INTEGER,last_modified TEXT,metadata_json TEXT);
CREATE TABLE verifications(id INTEGER,resource_version_id INTEGER,actor_resource_id INTEGER,verified_at TEXT,verification_kind TEXT,metadata_json TEXT);
CREATE TABLE resource_aliases(id INTEGER,project_id INTEGER,resource_id INTEGER,alias_uri TEXT,reason TEXT);
CREATE TABLE resource_access(resource_id INTEGER,tool TEXT,access_count INTEGER,first_access INTEGER,last_access INTEGER);
INSERT INTO schema_migrations VALUES(1,1),(2,2);
PRAGMA user_version=2;
INSERT INTO resources(id,project_id,namespace,canonical_uri,origin_kind,authority,status,current_version_id) VALUES
 (1,'source-project','okf','okf://source-project/guide','repository','repository','stable',102),
 (2,'source-project','symbol','symbol://source-project/Guide','local-derived','derived','stable',NULL);
UPDATE resources SET external_id='fixture',kind='document',title='Fixture',origin_id='fixture';
INSERT INTO resource_versions(id,resource_id,revision,source_format,body,content_hash,indexed_at) VALUES
 (101,1,'1','markdown','historical private body','source-hash-1',1),
 (102,1,'2','markdown','current private body','source-hash-2',2);
INSERT INTO content_segments(id,resource_version_id,ordinal,text) VALUES(501,101,0,'historical segment'),(502,102,0,'current segment');
INSERT INTO tags(resource_id,tag) VALUES(1,'authored');`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func toolsMigrationGit(t *testing.T, directory string, args ...string) string {
	t.Helper()
	if err := os.MkdirAll(directory, 0755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("git", append([]string{"-C", directory}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func mustJSON(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}
