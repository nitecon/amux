package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryProjectsMCPRealGateway(t *testing.T) {
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, id := range []string{"demo", "other<&", "dead"} {
		if err = store.InsertProject(t.Context(), storage.Project{Ident: id, ChannelName: id, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "code-symbol-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	home := t.TempDir()
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	session, ctx := connectCodeSymbolMCP(t, home, t.TempDir(), checkout, true)
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range listed.Tools {
		if tool.Name == "memory_projects" {
			found = true
			encoded, e := json.Marshal(tool.InputSchema)
			if e != nil {
				t.Fatal(e)
			}
			var schema struct {
				Type       string         `json:"type"`
				Properties map[string]any `json:"properties"`
			}
			if e = json.Unmarshal(encoded, &schema); e != nil || schema.Type != "object" || schema.Properties == nil || len(schema.Properties) != 0 {
				t.Fatalf("schema=%s err=%v", encoded, e)
			}
		}
	}
	if !found {
		t.Fatal("memory_projects missing")
	}
	call := func() string {
		t.Helper()
		r, e := session.CallTool(ctx, &sdk.CallToolParams{Name: "memory_projects", Arguments: json.RawMessage(`{}`)})
		if e != nil || r.IsError {
			t.Fatalf("memory_projects: %+v %v", r, e)
		}
		return codeSymbolText(t, r)
	}
	if got := call(); got != `<projects count="0"/>` {
		t.Fatalf("empty=%q", got)
	}
	api, err := client.New(host.URL, "code-symbol-test-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	for index, project := range []string{"demo", "demo", "other<&", "dead"} {
		body, typ := fmt.Sprintf("content %s %d", project, index), "user"
		res, e := api.PushMemories(t.Context(), project, []memory.PushItem{{Content: &body, MemoryType: &typ}})
		if e != nil || len(res.Results) != 1 || res.Results[0].GatewayMemoryID == nil {
			t.Fatalf("push %s: %+v %v", project, res, e)
		}
		if project == "dead" {
			if _, e = memory.ForgetCurrent(t.Context(), api, project, *res.Results[0].GatewayMemoryID); e != nil {
				t.Fatal(e)
			}
		}
	}
	if got := call(); got != "<projects count=\"2\">\n*demo (2)\n other&lt;&amp; (1)\n</projects>" {
		t.Fatalf("projects=%q", got)
	}
	local, localCtx := connectCodeSymbolMCP(t, home, t.TempDir(), checkout, false)
	defer local.Close()
	list, err := local.ListTools(localCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	available := false
	for _, tool := range list.Tools {
		if tool.Name == "memory_projects" {
			available = true
		}
	}
	if !available {
		t.Fatal("unbound memory_projects missing")
	}
	wrongHandler, err := gateway.NewHandler(store, "wrong-server-key")
	if err != nil {
		t.Fatal(err)
	}
	wrong := httptest.NewServer(wrongHandler)
	defer wrong.Close()
	defer wrongHandler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	wrongHome := t.TempDir()
	if err = config.SaveClient(filepath.Join(wrongHome, ".amux", "config.yaml"), config.Client{GatewayEndpoint: wrong.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	bad, badCtx := connectCodeSymbolMCP(t, wrongHome, t.TempDir(), checkout, true)
	defer bad.Close()
	r, e := bad.CallTool(badCtx, &sdk.CallToolParams{Name: "memory_projects", Arguments: json.RawMessage(`{}`)})
	if e != nil || !r.IsError || !strings.Contains(codeSymbolText(t, r), "401") {
		t.Fatalf("auth failure: %+v %v", r, e)
	}
}
