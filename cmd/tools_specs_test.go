package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

func TestToolsSpecsRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_SPECS_KEY", "fixture-key")
	t.Setenv("AMUX_GATEWAY_PROJECT", "demo")
	t.Setenv("AMUX_AGENT_SESSION_ID", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	t.Setenv("AMUX_AGENT_INSTANCE_ID", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	t.Setenv("AMUX_AGENT_PROVIDER", "codex")
	t.Setenv("AMUX_AGENT_OS", "linux")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); handler.ServeHTTP(w, r) }))
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_SPECS_KEY"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	anchor := filepath.Join(root, "anchor")
	bundle := filepath.Join(anchor, "bundle")
	if err = os.MkdirAll(filepath.Join(anchor, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"metadata":{"title":"Feature"},"large":9007199254740993,"items":[{"manifest_item_id":"item-1","title":"One","spec_file":"one.md"}]}`
	for name, body := range map[string]string{"manifest.json": manifest, "one.md": "file content"} {
		if err = os.WriteFile(filepath.Join(bundle, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(anchor, "body.md"), []byte("override body"), 0600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join("anchor", "bundle")
	if runtime.GOOS != "windows" {
		if err = os.Symlink(filepath.Join(anchor, "child"), filepath.Join(root, "link")); err != nil {
			t.Fatal(err)
		}
		source = "link/../bundle"
	}
	run := func(args ...string) (string, error) {
		out, _, e := runTextCommand(t, append([]string{"tools", "--directory", root, "specs"}, args...), "")
		return out, e
	}
	data := func(output string, target any) {
		t.Helper()
		_, body, ok := strings.Cut(output, "data:\n")
		if !ok {
			t.Fatalf("missing data: %q", output)
		}
		if err := json.Unmarshal([]byte(body), target); err != nil {
			t.Fatalf("data %q: %v", body, err)
		}
	}
	output, err := run("import", "--title", "Named", "--label", "test", "--body-file", "anchor/body.md", "--source-doc", "doc.md", "--actor-display-name", "Fixture Author", "--idempotency-key", "import-key", source)
	if err != nil || !strings.Contains(output, "imported spec\nprovenance:") || !strings.Contains(output, `"display_name":"Fixture Author"`) {
		t.Fatalf("import=%q %v", output, err)
	}
	var created client.SpecImportData
	data(output, &created)
	id, first := created.Artifact.ArtifactID, created.Version.ArtifactVersionID
	if id == "" || first == "" || created.Version.Body == nil || *created.Version.Body != "override body" {
		t.Fatalf("created=%+v", created)
	}
	workflow, err := store.StartWorkflowRun(t.Context(), storage.WorkflowRunInsert{ArtifactID: id, WorkflowKind: "spec_iteration", CoordinatorActorID: created.Artifact.CreatedByActorID})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"version", "--parent-version-id", first, "--version-label", "next", "--body", "second body", "--actor-display-name", "Fixture Author", "--idempotency-key", "version-key", "--workflow-run-id", workflow.Record.WorkflowRunID, id, source}
	output, err = run(args...)
	if err != nil {
		t.Fatalf("version=%q %v", output, err)
	}
	var version storage.ArtifactVersion
	data(output, &version)
	if version.ArtifactID != id || version.Body == nil || *version.Body != "second body" {
		t.Fatalf("version=%+v", version)
	}
	output, err = run(args...)
	if err != nil || !strings.Contains(output, "replay: true") {
		t.Fatalf("replay=%q %v", output, err)
	}
	var replay storage.ArtifactVersion
	data(output, &replay)
	if replay.ArtifactVersionID != version.ArtifactVersionID {
		t.Fatalf("replay changed version: %+v", replay)
	}
	output, err = run("accept", "--actor-display-name", "Fixture Acceptor", "--idempotency-key", "accept-key", id, version.ArtifactVersionID)
	if err != nil || !strings.Contains(output, "accepted spec version") || !strings.Contains(output, `"display_name":"Fixture Acceptor"`) {
		t.Fatalf("accept=%q %v", output, err)
	}
	beforeConflict := calls.Load()
	_, err = run("accept", "--actor-display-name", "Fixture Acceptor", "--idempotency-key", "accept-key", id, first)
	var responseErr *client.HTTPError
	if !errors.As(err, &responseErr) || responseErr.Status != http.StatusInternalServerError || calls.Load() != beforeConflict+1 {
		t.Fatalf("conflicting acceptance was not rejected once: %v", err)
	}
	output, err = run("manifest", id)
	if err != nil || !strings.Contains(output, "chunking_status:") || !strings.Contains(output, "9007199254740993") || !strings.Contains(output, "file content") {
		t.Fatalf("manifest=%q %v", output, err)
	}
	output, err = run("manifest-item", "--version-id", version.ArtifactVersionID, id, "item-1")
	if err != nil || !strings.Contains(output, "spec manifest item:") || !strings.Contains(output, "file content") {
		t.Fatalf("item=%q %v", output, err)
	}
	previous := calls.Load()
	if _, err = run("import", "--project", "other", source); err == nil {
		t.Fatal("cross-project binding accepted")
	}
	if _, err = run("import", "--body", "x", "--body-file", "anchor/body.md", source); err == nil {
		t.Fatal("conflicting bodies accepted")
	}
	if _, err = run("import", "--agent-id", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", source); err == nil {
		t.Fatal("other identity accepted")
	}
	if calls.Load() != previous {
		t.Fatal("invalid requests reached gateway")
	}
	if _, err = run("generate-tasks", id); err == nil {
		t.Fatal("retired command exposed")
	}
}
