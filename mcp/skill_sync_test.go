package mcp

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestSkillSyncMCPRealGateway(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_SYNC_TEST_KEY", "fixture-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(ctx, storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_SYNC_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "fixture.md"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(dir, "Example Skill")
	if err = os.Mkdir(skill, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("skill body"), 0600); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	sv, cl := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	go func() {
		done <- Start(runCtx, sv, Binding{Native: true, Project: "alpha", ConversationID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Origin: origin, Directory: &dir})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	client := sdk.NewClient(&sdk.Implementation{Name: "sync-test", Version: "1"}, nil)
	session, err := client.Connect(runCtx, cl, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	call := func(name string, args map[string]any) string {
		t.Helper()
		r, e := session.CallTool(runCtx, &sdk.CallToolParams{Name: name, Arguments: args})
		if e != nil || r.IsError {
			t.Fatalf("%s: %+v %v", name, r, e)
		}
		return codeSymbolText(t, r)
	}
	call("sync_push", map[string]any{"path": "fixture.md", "kind": "command"})
	call("sync_push", map[string]any{"path": "Example Skill", "kind": "skill"})
	if got := call("sync_list", map[string]any{}); !strings.Contains(got, "example-skill") || !strings.Contains(got, "fixture") {
		t.Fatalf("list %q", got)
	}
	call("sync_pull", map[string]any{"name": "example-skill", "destination": "pulled"})
	if got, err := os.ReadFile(filepath.Join(dir, "pulled", "example-skill", "SKILL.md")); err != nil || string(got) != "skill body" {
		t.Fatalf("skill pull=%q %v", got, err)
	}
	if err = os.WriteFile(filepath.Join(dir, "fixture.md"), []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	call("sync_pull", map[string]any{"name": "fixture", "destination": "pulled"})
	if got, err := os.ReadFile(filepath.Join(dir, "pulled", "fixture.md")); err != nil || string(got) != "original" {
		t.Fatalf("pull=%q %v", got, err)
	}
	call("sync_all", map[string]any{})
	record, err := store.Skill(ctx, "fixture")
	if err != nil || record == nil || record.Content == nil || *record.Content != "edited" {
		t.Fatalf("sync all record=%+v %v", record, err)
	}
	call("sync_delete", map[string]any{"name": "example-skill"})
	record, err = store.Skill(ctx, "example-skill")
	if err != nil || record != nil {
		t.Fatalf("delete=%+v %v", record, err)
	}
}
