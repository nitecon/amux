package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestNativeProjectMessageMCPUsesBoundProjectAndSession(t *testing.T) {
	ctx := t.Context()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "1")
	store, err := openMCPFixture(ctx, filepath.Join(t.TempDir(), "messages.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, project := range []string{"alpha", "private"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: "internal", RoomID: "fixture-room", Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "message-fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	})
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	client, err := gatewayclient.New(host.URL, "message-fixture-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	author := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "claude", OS: "linux"}
	reader := agent.Origin{SessionID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", InstanceID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Provider: "codex", OS: "linux"}
	directory := t.TempDir()
	binding := worker.HandoffBinding{Project: "alpha", ConversationID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Owner: author, Directory: directory}
	catalog := mcpTools(ctx, client, binding, directory, "", nil, false)
	other := binding
	other.Owner = reader
	other.Directory = t.TempDir()
	readerCatalog := mcpTools(ctx, client, other, other.Directory, "", nil, false)
	for _, spec := range projectMessageMCPTools {
		found := false
		for _, tool := range catalog.tools {
			if tool.Name == spec.Name {
				found = true
				if !json.Valid(tool.InputSchema) {
					t.Fatalf("invalid schema for %s", tool.Name)
				}
			}
		}
		if !found {
			t.Fatalf("missing native tool %s", spec.Name)
		}
	}
	local := mcpTools(ctx, nil, binding, directory, "", nil, true)
	for _, tool := range local.tools {
		if isProjectMessageMCP(tool.Name) {
			t.Fatalf("unbound local MCP exposes messaging: %s", tool.Name)
		}
	}
	call := func(catalog toolCatalog, name string, args any, out any) {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		result, err := catalog.call(ctx, name, raw)
		if err != nil || result.IsError || len(result.Content) != 1 {
			t.Fatalf("%s result=%+v error=%v", name, result, err)
		}
		if err := json.Unmarshal([]byte(result.Content[0].Text), out); err != nil {
			t.Fatalf("%s JSON=%q: %v", name, result.Content[0].Text, err)
		}
	}
	human, err := client.PostHumanProjectMessage(ctx, "alpha", gatewayclient.HumanProjectMessageInput{Content: "Please inspect this change", Author: "Fixture"})
	if err != nil {
		t.Fatal(err)
	}
	private, err := client.PostHumanProjectMessage(ctx, "private", gatewayclient.HumanProjectMessageInput{Content: "Private project request", Author: "Fixture"})
	if err != nil {
		t.Fatal(err)
	}
	var unread gatewayclient.UnreadProjectMessagesResponse
	call(catalog, "project_messages_unread", map[string]any{}, &unread)
	if len(unread.Messages) != 1 || unread.Messages[0].ID != human.MessageID {
		t.Fatalf("project unread=%+v", unread)
	}
	var confirmation struct {
		Confirmed bool `json:"confirmed"`
	}
	call(catalog, "project_message_confirm", map[string]any{"id": human.MessageID}, &confirmation)
	if !confirmation.Confirmed {
		t.Fatal("message was not confirmed")
	}
	call(catalog, "project_messages_unread", map[string]any{}, &unread)
	if len(unread.Messages) != 0 {
		t.Fatalf("confirmed message remained unread: %+v", unread)
	}
	call(readerCatalog, "project_messages_unread", map[string]any{}, &unread)
	if len(unread.Messages) != 1 || unread.Messages[0].ID != human.MessageID {
		t.Fatalf("another session lost its unread message: %+v", unread)
	}
	const literal = "literal $(touch never-created)\nsecond line"
	var sent gatewayclient.ProjectMessageReceipt
	call(catalog, "project_message_send", map[string]any{"body": literal, "event_at": "2026-01-01T01:00:00+01:00"}, &sent)
	stored, err := store.ProjectMessage(ctx, "alpha", sent.MessageID)
	if err != nil || stored == nil || stored.Content != literal || stored.AgentID == nil || *stored.AgentID != author.SessionID || stored.EventAt == nil || *stored.EventAt != 1767225600000 {
		t.Fatalf("stored native send=%+v %v", stored, err)
	}
	_, hostname := agent.MachineMetadata()
	if hostname != nil && (stored.Hostname == nil || *stored.Hostname != *hostname) {
		t.Fatalf("local hostname default=%+v", stored)
	}
	var reply gatewayclient.ProjectMessageReceipt
	call(catalog, "project_message_reply", map[string]any{"id": human.MessageID, "body": "reply body", "hostname": ""}, &reply)
	if reply.ParentMessageID == nil || *reply.ParentMessageID != human.MessageID {
		t.Fatalf("reply receipt=%+v", reply)
	}
	stored, err = store.ProjectMessage(ctx, "alpha", reply.MessageID)
	if err != nil || stored.Hostname == nil || *stored.Hostname != author.SessionID {
		t.Fatalf("empty hostname fallback=%+v %v", stored, err)
	}
	var action gatewayclient.ProjectMessageReceipt
	call(catalog, "project_message_action", map[string]any{"id": human.MessageID, "body": "Inspecting the widget"}, &action)
	stored, err = store.ProjectMessage(ctx, "alpha", action.MessageID)
	if err != nil || stored.Subject == nil || *stored.Subject != "[ACTION] Inspecting the widget" {
		t.Fatalf("action default=%+v %v", stored, err)
	}
	var resolved struct {
		Changed bool `json:"changed"`
	}
	call(catalog, "project_message_resolve", map[string]any{"id": reply.MessageID}, &resolved)
	if !resolved.Changed {
		t.Fatal("reply not resolved")
	}
	replyState, err := store.ProjectMessage(ctx, "alpha", reply.MessageID)
	if err != nil || replyState.ResolvedAt == nil || replyState.ResolvedBy == nil || *replyState.ResolvedBy != "agent:"+author.SessionID {
		t.Fatalf("reply resolution=%+v %v", replyState, err)
	}
	beforeRoot, err := store.GetProjectMessageThread(ctx, "alpha", human.MessageID)
	if err != nil || beforeRoot.Root.ResolvedAt != nil {
		t.Fatalf("reply resolution changed root: %+v %v", beforeRoot, err)
	}
	call(catalog, "project_message_resolve", map[string]any{"id": human.MessageID}, &resolved)
	if !resolved.Changed {
		t.Fatal("root not resolved")
	}
	thread, err := store.GetProjectMessageThread(ctx, "alpha", human.MessageID)
	if err != nil || thread.State != "resolved" || thread.Root.ResolvedBy == nil || *thread.Root.ResolvedBy != "agent:"+author.SessionID {
		t.Fatalf("resolved thread=%+v %v", thread, err)
	}
	var listed storage.ProjectMessageThreadList
	call(catalog, "project_messages_list", map[string]any{"state": "all"}, &listed)
	if len(listed.Threads) != 2 || listed.Counts.Resolved != 1 {
		t.Fatalf("listed=%+v", listed)
	}
	for _, entry := range listed.Threads {
		if entry.ProjectIdent != "alpha" || entry.ID == private.MessageID {
			t.Fatal("foreign thread leaked")
		}
	}
	call(catalog, "project_message_resolve", map[string]any{"id": private.MessageID}, &resolved)
	if resolved.Changed {
		t.Fatal("resolved a foreign project thread")
	}
	foreign, err := store.GetProjectMessageThread(ctx, "private", private.MessageID)
	if err != nil || foreign.State != "open" {
		t.Fatalf("foreign thread changed=%+v %v", foreign, err)
	}
	for _, args := range []json.RawMessage{json.RawMessage(`{"body":"spoof","agent_id":"foreign"}`), json.RawMessage(`{"body":"spoof","project":"private"}`), json.RawMessage(`{"body":"bad time","event_at":1.5}`), json.RawMessage(`null`)} {
		result, err := catalog.call(ctx, "project_message_send", args)
		if err != nil || !result.IsError {
			t.Fatalf("bad send args accepted=%s %+v %v", args, result, err)
		}
	}
	call(catalog, "project_messages_list", map[string]any{"state": "all"}, &listed)
	if len(listed.Threads) != 2 {
		t.Fatalf("bad arguments created messages: %+v", listed)
	}
	// Exercise the official SDK registration and argument schemas as well as
	// the direct catalog path above. This private gateway uses internal rooms.
	t.Setenv("AMUX_MESSAGE_SDK_KEY", "message-fixture-key")
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MESSAGE_SDK_KEY"}); err != nil {
		t.Fatal(err)
	}
	sdkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- Start(sdkCtx, serverTransport, Binding{Native: true, Project: binding.Project, ConversationID: binding.ConversationID, Origin: binding.Owner, Directory: &binding.Directory})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("MCP shutdown: %v", err)
		}
	})
	sdkClient := sdk.NewClient(&sdk.Implementation{Name: "native-messages-fixture", Version: "1"}, nil)
	session, err := sdkClient.Connect(sdkCtx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	actual, err := session.CallTool(sdkCtx, &sdk.CallToolParams{Name: "project_message_send", Arguments: map[string]any{"body": "SDK-native message"}})
	if err != nil || actual.IsError || len(actual.Content) != 1 {
		t.Fatalf("SDK message result=%+v %v", actual, err)
	}
	text, ok := actual.Content[0].(*sdk.TextContent)
	if !ok {
		t.Fatalf("SDK content=%T", actual.Content[0])
	}
	var sdkReceipt gatewayclient.ProjectMessageReceipt
	if err := json.Unmarshal([]byte(text.Text), &sdkReceipt); err != nil {
		t.Fatal(err)
	}
	sdkMessage, err := store.ProjectMessage(ctx, "alpha", sdkReceipt.MessageID)
	if err != nil || sdkMessage == nil || sdkMessage.Content != "SDK-native message" || sdkMessage.AgentID == nil || *sdkMessage.AgentID != author.SessionID {
		t.Fatalf("SDK stored message=%+v %v", sdkMessage, err)
	}
	invalidResolve, err := session.CallTool(sdkCtx, &sdk.CallToolParams{Name: "project_message_resolve", Arguments: map[string]any{"id": sdkReceipt.MessageID, "body": "not a resolve argument"}})
	if err == nil && !invalidResolve.IsError {
		t.Fatalf("SDK accepted a field belonging to another message operation: %+v", invalidResolve)
	}
	unchanged, err := store.ProjectMessage(ctx, "alpha", sdkReceipt.MessageID)
	if err != nil || unchanged == nil || unchanged.ResolvedAt != nil {
		t.Fatalf("invalid resolve changed the message: %+v %v", unchanged, err)
	}
	const exactTimestamp int64 = 9007199254740993
	precise, err := session.CallTool(sdkCtx, &sdk.CallToolParams{Name: "project_message_send", Arguments: map[string]any{"body": "exact numeric argument", "event_at": exactTimestamp}})
	if err != nil || precise.IsError || len(precise.Content) != 1 {
		t.Fatalf("SDK precise argument result=%+v %v", precise, err)
	}
	preciseText, ok := precise.Content[0].(*sdk.TextContent)
	if !ok {
		t.Fatalf("SDK content=%T", precise.Content[0])
	}
	var preciseReceipt gatewayclient.ProjectMessageReceipt
	if err := json.Unmarshal([]byte(preciseText.Text), &preciseReceipt); err != nil {
		t.Fatal(err)
	}
	preciseMessage, err := store.ProjectMessage(ctx, "alpha", preciseReceipt.MessageID)
	if err != nil || preciseMessage == nil || preciseMessage.EventAt == nil || *preciseMessage.EventAt != exactTimestamp {
		t.Fatalf("SDK changed a numeric argument: %+v %v", preciseMessage, err)
	}
	spoof, err := session.CallTool(sdkCtx, &sdk.CallToolParams{Name: "project_message_send", Arguments: map[string]any{"body": "spoof", "agent_id": "foreign"}})
	if err == nil && !spoof.IsError {
		t.Fatalf("SDK accepted identity override: %+v", spoof)
	}
}

func TestProjectMessageEventTimeForms(t *testing.T) {
	for _, value := range []string{`1767225600000`, `"1767225600000"`, `"2026-01-01T00:00:00Z"`, `"2026-01-01T01:00:00+01:00"`} {
		got, err := tools.ProjectMessageEventTime(json.RawMessage(value))
		if err != nil || got == nil || *got != 1767225600000 {
			t.Fatalf("event_at %s=%v %v", value, got, err)
		}
	}
	for _, value := range []string{`1.5`, `"tomorrow"`, `{}`, `true`} {
		if _, err := tools.ProjectMessageEventTime(json.RawMessage(value)); err == nil {
			t.Fatal(fmt.Sprintf("accepted invalid event_at %s", value))
		}
	}
	for _, value := range []string{"", `null`} {
		got, err := tools.ProjectMessageEventTime(json.RawMessage(value))
		if err != nil || got != nil {
			t.Fatalf("optional event_at=%v %v", got, err)
		}
	}
	if got := string(projectMessageWriteSchema(false)); strings.Contains(got, `"id"`) {
		t.Fatalf("send schema accepts a parent: %s", got)
	}
}
