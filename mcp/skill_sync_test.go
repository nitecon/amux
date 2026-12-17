package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestSkillSyncMCPRealGateway(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_SYNC_TEST_KEY", "fixture-key")
	store, err := openMCPFixture(ctx, filepath.Join(t.TempDir(), "gateway.db"))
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

// The explicit Linux reference is extracted from the pinned v2.0.0 release.
// It must be provided by the test runner; no binary is downloaded here.
func TestPinnedSkillSyncInteroperability(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS_MCP")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS_MCP not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	verify := func() {
		t.Helper()
		data, err := os.ReadFile(binary)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != "98f5668a1811bc2404909f1b6393fa110b9546a5d6071058bc3f1214d2416cc1" {
			t.Fatal("reference binary SHA-256 does not match pinned Linux release")
		}
	}
	verify()
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	skill := filepath.Join(dir, "sample")
	if err = os.Mkdir(skill, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(skill, "SKILL.md")
	if err = os.WriteFile(file, []byte("original skill\n"), 0600); err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(dir, "command.md")
	if err = os.WriteFile(command, []byte("command body\n"), 0600); err != nil {
		t.Fatal(err)
	}
	agents := filepath.Join(home, ".agentic", "agents")
	if err = os.MkdirAll(agents, 0700); err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(agents, "agent.md")
	if err = os.WriteFile(agent, []byte("agent body\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store, err := openMCPFixture(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var uploads atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/skills/") {
			uploads.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "fixture-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=", "HOME=" + home, "USERPROFILE=" + home, "APPDATA=" + home, "LOCALAPPDATA=" + home, "XDG_CONFIG_HOME=" + home, "XDG_CACHE_HOME=" + home, "XDG_DATA_HOME=" + home, "TMPDIR=" + home, "TMP=" + home, "TEMP=" + home, "AGENT_TOOLS_STATE_DIR=" + filepath.Join(home, "tools"), "AGENT_MEMORY_DIR=" + filepath.Join(home, "memory"), "GATEWAY_URL=" + host.URL, "GATEWAY_API_KEY=fixture-key", "AGENT_TOOLS_NO_UPDATE=1", "AGENT_MEMORY_NO_UPDATE=1", "AGENT_MEMORY_GATEWAY_AUTO_SYNC=0", "HF_HUB_OFFLINE=1", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "ALL_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1,localhost,::1", "RUST_LOG=error"}
	if root := os.Getenv("SystemRoot"); root != "" {
		cmd.Env = append(cmd.Env, "SystemRoot="+root)
	}
	sdkClient := sdk.NewClient(&sdk.Implementation{Name: "sync-reference-test", Version: "1"}, nil)
	session, err := sdkClient.Connect(ctx, &sdk.CommandTransport{Command: cmd}, &sdk.ClientSessionOptions{ProtocolVersion: "2024-11-05"})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	call := func(t *testing.T, name string, args map[string]any) string {
		t.Helper()
		result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s: %+v %v", name, result, err)
		}
		text := codeSymbolText(t, result)
		if strings.HasPrefix(text, "Error") {
			t.Fatalf("%s: %s", name, text)
		}
		return text
	}
	for _, item := range []struct{ path, kind string }{{skill, "skill"}, {command, "command"}, {agent, "agent"}} {
		call(t, "sync_push", map[string]any{"path": item.path, "kind": item.kind})
	}
	list := call(t, "sync_list", map[string]any{})
	for _, name := range []string{"sample", "command", "agent"} {
		if !strings.Contains(list, name) {
			t.Fatalf("list missing %s: %q", name, list)
		}
	}
	before, err := store.Skill(ctx, "sample")
	if err != nil || before == nil {
		t.Fatalf("legacy push: %+v %v", before, err)
	}
	for _, tc := range []struct{ name, link, target, content string }{
		{"command", "command.md", "command-target.md", "command body\n"},
		{"sample", "sample/SKILL.md", "sample/skill-target.md", "original skill\n"},
	} {
		t.Run("dangling_"+tc.name, func(t *testing.T) {
			for _, reference := range []bool{false, true} {
				dest := t.TempDir()
				link := filepath.Join(dest, filepath.FromSlash(tc.link))
				if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Base(tc.target), link); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				if reference {
					call(t, "sync_pull", map[string]any{"name": tc.name, "destination": dest})
				} else if _, err := tools.SyncPull(ctx, client, dir, tc.name, dest); err != nil {
					t.Fatal(err)
				}
				info, err := os.Lstat(link)
				if err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("reference=%v link=%v err=%v", reference, info, err)
				}
				body, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(tc.target)))
				if err != nil || string(body) != tc.content {
					t.Fatalf("reference=%v body=%q err=%v", reference, body, err)
				}
			}
		})
	}
	destination := t.TempDir()
	for _, item := range []struct{ name, rel, want string }{{"sample", "sample/SKILL.md", "original skill\n"}, {"command", "command.md", "command body\n"}, {"agent", "agent.md", "agent body\n"}} {
		if _, err = tools.SyncPull(ctx, client, dir, item.name, destination); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(filepath.Join(destination, filepath.FromSlash(item.rel)))
		if err != nil || string(body) != item.want {
			t.Fatalf("native pull %s: %q %v", item.name, body, err)
		}
	}
	uploads.Store(0)
	out, err := tools.SyncAll(ctx, client, dir, "")
	if err != nil || uploads.Load() != 0 {
		t.Fatalf("unchanged sync: %q %v uploads=%d", out, err, uploads.Load())
	}
	after, err := store.Skill(ctx, "sample")
	if err != nil || after == nil || !bytes.Equal(before.ZipData, after.ZipData) {
		t.Fatalf("reference ZIP changed: %v", err)
	}
	if err = os.WriteFile(file, []byte("changed skill\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = tools.SyncAll(ctx, client, dir, "")
	if err != nil || uploads.Load() != 1 {
		t.Fatalf("edited sync: %q %v uploads=%d", out, err, uploads.Load())
	}
	refDest := t.TempDir()
	call(t, "sync_pull", map[string]any{"name": "sample", "destination": refDest})
	body, err := os.ReadFile(filepath.Join(refDest, "sample", "SKILL.md"))
	if err != nil || string(body) != "changed skill\n" {
		t.Fatalf("legacy pull %q %v", body, err)
	}
	call(t, "sync_delete", map[string]any{"name": "agent"})
	agentRecord, err := store.Skill(ctx, "agent")
	if err != nil || agentRecord != nil {
		t.Fatalf("legacy delete %+v %v", agentRecord, err)
	}
	verify()
}
