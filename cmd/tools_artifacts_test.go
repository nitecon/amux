package main

import (
	"context"
	"encoding/json"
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
	"github.com/nitecon/amux/storage"
)

func TestToolsArtifactsRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_ARTIFACT_KEY", "key")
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
	handler, err := gateway.NewHandler(store, "key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); handler.ServeHTTP(w, r) }))
	defer host.Close()
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_ARTIFACT_KEY"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "manifest.json"), []byte(`{"title":"Design","large":9007199254740993,"items":[{"manifest_item_id":"one","title":"One"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "body.md"), []byte("comment body"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		out, _, e := runTextCommand(t, append([]string{"tools", "--directory", root}, args...), "")
		return out, e
	}
	decode := func(out string, v any) {
		t.Helper()
		_, s, ok := strings.Cut(out, "data:\n")
		if !ok {
			t.Fatalf("missing data: %s", out)
		}
		if e := json.Unmarshal([]byte(s), v); e != nil {
			t.Fatal(e)
		}
	}
	out, err := run("specs", "import", "--body", "first body", "--label", "feature", "manifest.json")
	if err != nil {
		t.Fatalf("import %s: %v", out, err)
	}
	var created client.SpecImportData
	decode(out, &created)
	id, first := created.Artifact.ArtifactID, created.Version.ArtifactVersionID
	out, err = run("specs", "version", "--body", "second body", id, "manifest.json")
	if err != nil {
		t.Fatalf("version %s: %v", out, err)
	}
	var v storage.ArtifactVersion
	decode(out, &v)
	for _, tc := range []struct {
		args []string
		want string
	}{{[]string{"artifacts", "list", "--kind", "spec", "--label", "feature"}, id}, {[]string{"artifacts", "get", id}, "second body"}, {[]string{"artifacts", "versions", id}, first}, {[]string{"artifacts", "diff", id, first, v.ArtifactVersionID}, "second body"}, {[]string{"artifacts", "comments", id, "list"}, "(none)"}} {
		out, err = run(tc.args...)
		if err != nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%v: %q %v", tc.args, out, err)
		}
	}
	out, err = run("artifacts", "get", id)
	if err != nil || !strings.Contains(out, "9007199254740993") {
		t.Fatalf("artifact numeric metadata %q: %v", out, err)
	}
	if strings.Count(out, "["+id+"] Design\n") != 1 {
		t.Fatalf("artifact title should appear once: %q", out)
	}
	out, err = run("artifacts", "comments", id, "add", "--body-file", "body.md", "--idempotency-key", "comment-key")
	if err != nil {
		t.Fatalf("add %q: %v", out, err)
	}
	comments, err := store.ArtifactComments(t.Context(), "demo", id)
	if err != nil || len(comments) != 1 {
		t.Fatalf("comments %+v %v", comments, err)
	}
	commentID := comments[0].CommentID
	out, err = run("artifacts", "comments", id, "add", "--body-file", "body.md", "--idempotency-key", "comment-key")
	if err != nil || !strings.Contains(out, "replay: true") {
		t.Fatalf("replay %q: %v", out, err)
	}
	for _, action := range []string{"resolve", "reopen"} {
		out, err = run("artifacts", "comments", id, action, commentID, "--note", "reviewed")
		if err != nil {
			t.Fatalf("%s %q: %v", action, out, err)
		}
	}
	out, err = run("artifacts", "comment", id, "--body", "alias body")
	if err != nil {
		t.Fatalf("alias %q: %v", out, err)
	}
	out, err = run("artifacts", "comments", id, "list")
	if err != nil || !strings.Contains(out, "comment body") || !strings.Contains(out, "alias body") {
		t.Fatalf("comment list %q: %v", out, err)
	}
	before := calls.Load()
	for _, args := range [][]string{
		{"artifacts", "comments", id, "list", "--body", "x"},
		{"artifacts", "comments", id, "list", "--idempotency-key", "x"},
		{"artifacts", "comments", id, "resolve", commentID, "--body", "x"},
		{"artifacts", "comments", id, "reopen", commentID, "--target-kind", "artifact"},
		{"artifacts", "comments", id, "add", "--body", "x", "--note", "x"},
		{"artifacts", "comment", id, "--body", "x", "--note", "x"},
	} {
		if _, err = run(args...); err == nil || calls.Load() != before {
			t.Fatalf("invalid flags %v: %v, requests=%d", args, err, calls.Load()-before)
		}
	}
	if _, err = run("artifacts", "comment", "--project", "other", id, "--body", "x"); err == nil || calls.Load() != before {
		t.Fatalf("identity %v", err)
	}
}
