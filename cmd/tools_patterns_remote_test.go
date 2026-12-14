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
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func TestStandalonePatternCommandsRealGateway(t *testing.T) {
	clearWorkerBinding(t)
	const boundSession, boundInstance, boundConversation = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	var bound atomic.Bool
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
		for name, value := range map[string]string{
			"X-Agent-Id": boundSession, "X-Agent-Session-Id": boundSession, "X-Agent-Instance-Id": boundInstance,
			"X-Agent-Provider": "claude", "X-Agent-OS": "linux", "X-Agent-Conversation-Id": boundConversation,
		} {
			if !bound.Load() {
				value = ""
			}
			if r.Header.Get(name) != value {
				t.Errorf("%s = %q, want %q", name, r.Header.Get(name), value)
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

	// A bound worker carries its complete caller, conversation included, on
	// every pattern request, and authors what it publishes.
	for key, value := range map[string]string{
		"AMUX_AGENT_SESSION_ID": boundSession, "AMUX_AGENT_INSTANCE_ID": boundInstance, "AMUX_AGENT_PROVIDER": "claude",
		"AMUX_AGENT_OS": "linux", "AMUX_AGENT_CONVERSATION_ID": boundConversation,
	} {
		t.Setenv(key, value)
	}
	bound.Store(true)
	if err = os.WriteFile(filepath.Join(dir, "bound.json"), []byte(`[{"title":"Bound","slug":"bound","body":"three"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	output, err = run("publish", "--file", "bound.json")
	if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.Created != 1 || result.Items[0].Pattern.Author != boundSession {
		t.Fatalf("bound publish=%q %v", output, err)
	}
	if _, err = run("use", "bound"); err != nil {
		t.Fatalf("bound use: %v", err)
	}
	if _, err = run("check"); err != nil {
		t.Fatalf("bound check: %v", err)
	}
}
