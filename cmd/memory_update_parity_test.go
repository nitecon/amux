package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

// TestMemoryUpdateCLIAndMCPStoreTheSameRecord applies each update to two
// identical records, one through `amux memory update` and one through the MCP
// memory_update tool, and requires the same stored result from both.
func TestMemoryUpdateCLIAndMCPStoreTheSameRecord(t *testing.T) {
	ctx := t.Context()
	// Compare adapters running as the same caller, including writer attribution.
	for key, value := range map[string]string{
		"AMUX_AGENT_SESSION_ID":  "22222222-2222-4222-8222-222222222222",
		"AMUX_AGENT_INSTANCE_ID": "33333333-3333-4333-8333-333333333333",
		"AMUX_AGENT_PROVIDER":    "claude", "AMUX_AGENT_OS": "linux",
		"AMUX_AGENT_CONVERSATION_ID": "11111111-1111-4111-8111-111111111111",
	} {
		t.Setenv(key, value)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_PARITY_TEST_KEY", "memory-parity-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "parity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "parity", ChannelName: "parity", RoomID: "parity", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "memory-parity-test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_PARITY_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	client, err := gatewayclient.New(host.URL, "memory-parity-test-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}

	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	mcpCtx, stopMCP := context.WithCancel(ctx)
	defer stopMCP()
	go func() {
		_ = newMCPCommand(serverTransport).Run(mcpCtx, []string{"amux", "--project", "parity",
			"--conversation", "11111111-1111-4111-8111-111111111111", "--session", "22222222-2222-4222-8222-222222222222",
			"--instance", "33333333-3333-4333-8333-333333333333", "--provider", "claude", "--os", "linux"})
	}()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "parity-test", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	updateMCP := func(arguments map[string]string) (string, bool) {
		t.Helper()
		raw, err := json.Marshal(arguments)
		if err != nil {
			t.Fatal(err)
		}
		result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "memory_update", Arguments: json.RawMessage(raw)})
		if err != nil {
			return err.Error(), true
		}
		text := ""
		if len(result.Content) != 0 {
			text = result.Content[0].(*sdk.TextContent).Text
		}
		return text, result.IsError
	}

	// Each kind creates one more record. The gateway links a repeated plain
	// push to the earlier record, so every record gets its own content.
	created := 0
	nextContent := func() string {
		created++
		return fmt.Sprintf("original parity content %d", created)
	}
	startTags := []string{"one", "two"}
	pushed := func(scope, content string, item memory.PushItem) string {
		t.Helper()
		memoryType := "user"
		item.Content, item.MemoryType, item.Tags = &content, &memoryType, &startTags
		response, err := client.PushMemories(ctx, scope, []memory.PushItem{item})
		if err != nil || len(response.Results) != 1 || response.Results[0].Action != "created" {
			t.Fatalf("push fixture=%+v err=%v", response, err)
		}
		return *response.Results[0].GatewayMemoryID
	}
	kinds := map[string]func(scope, content string) string{
		"stored": func(scope, content string) string {
			result, err := memory.StoreCurrent(ctx, client, scope, memory.StoreRequest{Content: content, Tags: startTags})
			if err != nil {
				t.Fatal(err)
			}
			return *result.GatewayMemoryID
		},
		"plain": func(scope, content string) string { return pushed(scope, content, memory.PushItem{}) },
		"document without snapshot": func(scope, content string) string {
			hash := strings.Repeat("c", 64)
			okf, err := json.Marshal(map[string]any{"version": 1, "format": "okf-markdown", "revision": 2, "semantic_hash": hash,
				"document": "---\ntype: Runbook\ntitle: Kept title\ndescription: Kept description\n---\n" + content})
			if err != nil {
				t.Fatal(err)
			}
			return pushed(scope, content, memory.PushItem{ConceptHash: &hash, OKF: okf})
		},
	}
	type update struct {
		name                string
		content, typ, tags  *string
		wantContent, wantTy string
		wantTags            []string
	}
	text := func(value string) *string { return &value }
	updates := []update{
		{name: "content only", content: text("new content"), wantContent: "new content", wantTy: "user", wantTags: startTags},
		{name: "tags only", tags: text("three, four"), wantTy: "user", wantTags: []string{"three", "four"}},
		{name: "clear tags", tags: text(""), wantTy: "user", wantTags: []string{}},
		{name: "type only", typ: text("feedback"), wantTy: "feedback", wantTags: startTags},
		{name: "all three", content: text("all new"), typ: text("reference"), tags: text("five"), wantContent: "all new", wantTy: "reference", wantTags: []string{"five"}},
	}
	for _, scope := range []string{"parity", memory.GlobalScopeIdent} {
		scopeArgs, scopeName := []string{"--project", "parity"}, "project"
		if scope == memory.GlobalScopeIdent {
			scopeArgs, scopeName = []string{"--scope", "global"}, "global"
		}
		for kind, create := range kinds {
			for _, change := range updates {
				t.Run(scopeName+"/"+kind+"/"+change.name, func(t *testing.T) {
					cliStart, mcpStart := nextContent(), nextContent()
					cliID, mcpID := create(scope, cliStart), create(scope, mcpStart)
					cliBefore, err := memory.CurrentRecord(ctx, client, scope, cliID)
					if err != nil {
						t.Fatal(err)
					}
					mcpBefore, err := memory.CurrentRecord(ctx, client, scope, mcpID)
					if err != nil {
						t.Fatal(err)
					}
					// The CLI call selects its record by ID prefix, the MCP call by full ID.
					cliArgs := append([]string{"memory", "update"}, scopeArgs...)
					mcpArgs := map[string]string{"id": mcpID, "scope": scopeName}
					if change.content != nil {
						cliArgs, mcpArgs["content"] = append(cliArgs, "--content", *change.content), *change.content
					}
					if change.typ != nil {
						cliArgs, mcpArgs["memory_type"] = append(cliArgs, "--memory-type", *change.typ), *change.typ
					}
					if change.tags != nil {
						cliArgs, mcpArgs["tags"] = append(cliArgs, "--tags", *change.tags), *change.tags
					}
					if output, err := runMemoryCLI(ctx, append(cliArgs, cliID[:8])...); err != nil || !strings.Contains(output, `"action":"updated"`) {
						t.Fatalf("CLI update output=%q err=%v", output, err)
					}
					if output, failed := updateMCP(mcpArgs); failed || !strings.Contains(output, `"action":"updated"`) {
						t.Fatalf("MCP update output=%q failed=%v", output, failed)
					}
					cliAfter, err := memory.CurrentRecord(ctx, client, scope, cliID)
					if err != nil {
						t.Fatal(err)
					}
					mcpAfter, err := memory.CurrentRecord(ctx, client, scope, mcpID)
					if err != nil {
						t.Fatal(err)
					}
					for adapter, pair := range map[string][2]storage.GatewayMemory{"CLI": {cliBefore, cliAfter}, "MCP": {mcpBefore, mcpAfter}} {
						before, after := pair[0], pair[1]
						wantContent := change.wantContent
						if wantContent == "" {
							wantContent = before.Content
						}
						if after.Content != wantContent || after.MemoryType != change.wantTy || !slices.Equal(after.Tags, change.wantTags) {
							t.Fatalf("%s stored content=%q type=%q tags=%v", adapter, after.Content, after.MemoryType, after.Tags)
						}
						if after.ID != before.ID || after.ProjectIdent != before.ProjectIdent || after.CreatedAt != before.CreatedAt {
							t.Fatalf("%s changed identity: before=%+v after=%+v", adapter, before, after)
						}
						// Two records share one scope revision counter, so each update
						// advances its own record past both earlier writes exactly once.
						if after.ServerRevision <= before.ServerRevision {
							t.Fatalf("%s revision %d did not advance from %d", adapter, after.ServerRevision, before.ServerRevision)
						}
					}
					if mcpAfter.ServerRevision != cliAfter.ServerRevision+1 {
						t.Fatalf("each update must write once: CLI revision=%d MCP revision=%d", cliAfter.ServerRevision, mcpAfter.ServerRevision)
					}
					if got, want := comparableMemory(t, mcpAfter, mcpStart), comparableMemory(t, cliAfter, cliStart); got != want {
						t.Fatalf("stored records differ\nCLI: %s\nMCP: %s", want, got)
					}
					if kind != "plain" && !strings.HasSuffix(storedDocument(t, cliAfter), cliAfter.Content) {
						t.Fatalf("stored document does not carry the content: %q", storedDocument(t, cliAfter))
					}
					if kind == "document without snapshot" && !strings.Contains(storedDocument(t, cliAfter), "title: Kept title\ndescription: Kept description") {
						t.Fatalf("stored document lost its description: %q", storedDocument(t, cliAfter))
					}
				})
			}
		}
	}

	t.Run("no fields", func(t *testing.T) {
		id := kinds["stored"]("parity", nextContent())
		_, cliErr := runMemoryCLI(ctx, "memory", "update", "--project", "parity", id)
		mcpOutput, failed := updateMCP(map[string]string{"id": id})
		const want = "at least one of content, memory type or tags"
		if cliErr == nil || !strings.Contains(cliErr.Error(), want) || !failed || !strings.Contains(mcpOutput, want) {
			t.Fatalf("CLI err=%v MCP output=%q failed=%v", cliErr, mcpOutput, failed)
		}
	})
}

func storedDocument(t *testing.T, record storage.GatewayMemory) string {
	t.Helper()
	var envelope struct {
		Document string `json:"document"`
	}
	if err := json.Unmarshal(record.OKF, &envelope); err != nil {
		t.Fatalf("stored OKF envelope: %v", err)
	}
	return envelope.Document
}

// comparableMemory renders everything an update stores except the values that
// must differ between two records: the ID, the starting content, revisions,
// timestamps and the hashes that cover them.
func comparableMemory(t *testing.T, record storage.GatewayMemory, startContent string) string {
	t.Helper()
	view := map[string]any{"content": record.Content, "type": record.MemoryType, "tags": record.Tags,
		"has_concept_hash": record.ConceptHash != nil, "source_agent": record.SourceAgentID, "source_client": record.SourceClient}
	if len(record.OKF) != 0 {
		view["document"] = storedDocument(t, record)
	}
	var root map[string]json.RawMessage
	provenance, err := json.Marshal(record.Provenance)
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(provenance, &root) == nil && root["_amux_memory_current"] != nil {
		var current struct {
			SnapshotJSON     string `json:"snapshot_json"`
			SemanticRevision int64  `json:"semantic_revision"`
		}
		if err := json.Unmarshal(root["_amux_memory_current"], &current); err != nil {
			t.Fatal(err)
		}
		view["snapshot"], view["semantic_revision"] = current.SnapshotJSON, current.SemanticRevision
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(strings.ReplaceAll(string(encoded), record.ID, "ID"), startContent, "START")
}
