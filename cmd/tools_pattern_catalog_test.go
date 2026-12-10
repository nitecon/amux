package main

import (
	"context"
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
	"github.com/nitecon/amux/storage"
)

func TestToolsPatternCatalogRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_PATTERN_KEY", "fixture-key")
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
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); handler.ServeHTTP(w, r) }))
	defer host.Close()
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_PATTERN_KEY"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "body.md"), []byte("pattern body"), 0600); err != nil {
		t.Fatal(err)
	}
	body := "body.md"
	if runtime.GOOS != "windows" {
		if err = os.Mkdir(filepath.Join(root, "child"), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(filepath.Join(root, "child"), filepath.Join(root, "link")); err != nil {
			t.Fatal(err)
		}
		body = "link/../body.md"
	}
	run := func(args ...string) (string, error) {
		out, _, e := runTextCommand(t, append([]string{"tools", "--directory", root, "patterns"}, args...), "")
		return out, e
	}
	out, err := run("create", "--title", "Pattern One", "--slug", "pattern-one", "--body-file", body, "--version", "latest", "--label", "go", "--category", "design")
	if err != nil {
		t.Fatalf("create %q: %v", out, err)
	}
	pattern, err := store.GetPattern(t.Context(), "pattern-one")
	if err != nil || pattern == nil || pattern.Author != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
		t.Fatalf("stored pattern %+v %v", pattern, err)
	}
	if out, err = run("create", "--title", "Draft Example", "--slug", "draft-example", "--body-file", body); err != nil {
		t.Fatalf("create default pattern %q: %v", out, err)
	}
	draft, err := store.GetPattern(t.Context(), "draft-example")
	if err != nil || draft == nil || draft.Version != "draft" || draft.State != "active" {
		t.Fatalf("default pattern %+v: %v", draft, err)
	}
	out, err = run("list")
	if err != nil || strings.Contains(out, "Draft Example") {
		t.Fatalf("default list %q: %v", out, err)
	}
	out, err = run("search", "Draft Example")
	if err != nil || !strings.Contains(out, "Draft Example") {
		t.Fatalf("unfiltered search %q: %v", out, err)
	}
	for _, args := range [][]string{{"list", "--category", "design"}, {"search", "Pattern", "--label", "go", "--category", "design"}, {"get", "pattern-one"}} {
		out, err = run(args...)
		if err != nil || !strings.Contains(out, "Pattern One") {
			t.Fatalf("%v: %q %v", args, out, err)
		}
	}
	out, err = run("update", "--title", "Revised", "pattern-one")
	if err != nil || !strings.Contains(out, "updated pattern") {
		t.Fatalf("update %q: %v", out, err)
	}
	updated, err := store.GetPattern(t.Context(), "pattern-one")
	if err != nil || updated.Body != "pattern body" || len(updated.Labels) != 2 {
		t.Fatalf("update preserved fields %+v: %v", updated, err)
	}
	for i := 0; i < 2; i++ {
		if out, err = run("comment", "pattern-one", "same message"); err != nil {
			t.Fatalf("comment %q: %v", out, err)
		}
	}
	out, err = run("comments", "pattern-one")
	if err != nil || strings.Count(out, "same message") != 2 {
		t.Fatalf("comments %q: %v", out, err)
	}
	before := calls.Load()
	if _, err = run("get", "--agent-id", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "pattern-one"); err == nil || calls.Load() != before {
		t.Fatalf("identity mismatch %v calls %d", err, calls.Load()-before)
	}
	if _, err = run("create", "--title", "x", "--body-file", "missing"); err == nil || calls.Load() != before {
		t.Fatalf("missing body %v calls %d", err, calls.Load()-before)
	}
	t.Setenv("AMUX_PATTERN_KEY", "wrong-key")
	if _, err = run("get", "pattern-one"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("invalid gateway credentials: %v", err)
	}
	t.Setenv("AMUX_PATTERN_KEY", "fixture-key")
	out, err = run("delete", "pattern-one")
	if err != nil || !strings.Contains(out, "deleted pattern pattern-one") {
		t.Fatalf("delete %q: %v", out, err)
	}
	out, err = run("list")
	if err != nil || out != "(no patterns)\n" {
		t.Fatalf("empty list %q: %v", out, err)
	}
}
