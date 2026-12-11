package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func TestStandalonePatternCommandsRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_PATTERN_CLI_KEY", "private-key")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	handler, err := gateway.NewHandler(store, "private-key")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-key" {
			t.Error("missing gateway credential")
		}
		for _, name := range []string{"X-Agent-Id", "X-Agent-Session-Id", "X-Agent-Instance-Id", "X-Agent-Provider", "X-Agent-OS"} {
			if r.Header.Get(name) != "" {
				t.Errorf("invented %s", name)
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(host.Close)
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_PATTERN_CLI_KEY"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	input := `{"patterns":[{"title":"Authored","slug":"authored","body":"one","author":"local author"},{"title":"Default","slug":"default","body":"two"}]}`
	if err = os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		return runMemoryCLI(t.Context(), append([]string{"tools", "--directory", dir, "patterns"}, args...)...)
	}
	output, err := run("publish", "--file", "catalog.json")
	var result tools.PatternPublishResult
	if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.Created != 2 || result.Items[0].Pattern.Author != "local author" || result.Items[1].Pattern.Author != "user" {
		t.Fatalf("publish=%q %v", output, err)
	}
	output, err = run("publish", "--file", "catalog.json")
	if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.Updated != 2 {
		t.Fatalf("update=%q %v", output, err)
	}
	output, err = run("use", "--path", `src\main.go`, "authored")
	var usage tools.PatternUsage
	if err != nil || json.Unmarshal([]byte(output), &usage) != nil || usage.ID != result.Items[0].Pattern.ID || len(usage.Paths) != 1 || usage.Paths[0] != "src/main.go" {
		t.Fatalf("use=%q %v", output, err)
	}
	output, err = run("check")
	var checks []tools.PatternCheck
	if err != nil || json.Unmarshal([]byte(output), &checks) != nil || len(checks) != 1 || checks[0].Usage.ID != usage.ID || checks[0].Status != "active" {
		t.Fatalf("check=%q %v", output, err)
	}
	if _, err = store.DeletePattern(t.Context(), usage.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = run("use", "default"); err != nil {
		t.Fatal(err)
	}
	output, err = run("check")
	if err != nil || json.Unmarshal([]byte(output), &checks) != nil || len(checks) != 2 || checks[0].Usage.ID != usage.ID || checks[0].Status != "missing" || len(checks[0].Usage.Paths) != 1 || checks[1].Status != "active" {
		t.Fatalf("stale check=%q %v", output, err)
	}
	if err = os.WriteFile(filepath.Join(dir, "derived.json"), []byte(`{"title":"Derived Slug","body":"original body"}`), 0600); err != nil {
		t.Fatal(err)
	}
	output, err = run("publish", "--file", "derived.json")
	if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.Created != 1 || result.Items[0].Pattern.Slug != "derived-slug" {
		t.Fatalf("derived publish=%q %v", output, err)
	}
	output, err = run("publish", "--file", "derived.json")
	if err == nil || !strings.Contains(err.Error(), "409") || !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), "explicit slug") {
		t.Fatalf("repeat derived publish=%q %v", output, err)
	}
	saved, err := store.GetPattern(t.Context(), "derived-slug")
	if err != nil || saved == nil || saved.Body != "original body" {
		t.Fatalf("conflict changed original: %+v %v", saved, err)
	}
	if _, err = run("use"); err == nil {
		t.Fatal("missing pattern id accepted")
	}
	partial := `[{"title":"Confirmed","slug":"confirmed","body":"ok"},{"title":"Rejected","slug":"rejected","body":"bad","version":"invalid"}]`
	if err = os.WriteFile(filepath.Join(dir, "partial.json"), []byte(partial), 0600); err != nil {
		t.Fatal(err)
	}
	output, err = run("publish", "--file", "partial.json")
	if err == nil || json.Unmarshal([]byte(output), &result) != nil || result.Created != 1 || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("partial=%q %v", output, err)
	}
}
