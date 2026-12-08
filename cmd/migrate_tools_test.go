package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestToolsMigrationCLIReviewApplyRetryAndDirtyRefusal(t *testing.T) {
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
	args := []string{"--migrate", "tools", "--source", source, "--mapping", mapping}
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
