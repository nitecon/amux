package hud

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestConversationLabelShowsMachineAgentProviderAndTime(t *testing.T) {
	created := time.Date(2026, 11, 25, 21, 4, 0, 0, time.Local)
	owner := agent.Origin{SessionID: "session-a", Provider: "claude"}
	name := "Registered reviewer"
	host := "Defcon2"
	fleet := "Fleet1"
	tests := []struct {
		name  string
		host  *string
		fleet *string
		want  string
	}{
		{name: "unknown host", want: name + " (Claude) @ Nov 25, 2026 21:04"},
		{name: "owner host", host: &host, want: "Defcon2 - " + name + " (Claude) @ Nov 25, 2026 21:04"},
		{name: "fleet overrides owner host", host: &host, fleet: &fleet, want: "Fleet1 - " + name + " (Claude) @ Nov 25, 2026 21:04"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := storage.Conversation{
				ID: "13599c49-0000", Provider: "claude", Owner: owner, CreatedAt: created.UnixMilli(),
				OwnerHostname: tt.host, FleetHostname: tt.fleet,
				OwnerAttribution: &agent.Attribution{AgentID: "durable-agent", DisplayName: name, Origin: owner},
			}
			if got := conversationLabel(c); got != tt.want {
				t.Errorf("conversationLabel()\n Recv: %#v\n Want: %#v", got, tt.want)
			}
		})
	}
}

// captureChatView writes a PNG of the canvas when AMUX_CHAT_SNAPSHOT_DIR names
// a directory, so a restyle can be reviewed without a display.
func captureChatView(t *testing.T, name string, canvas fyne.Canvas) {
	t.Helper()
	directory := os.Getenv("AMUX_CHAT_SNAPSHOT_DIR")
	if directory == "" {
		return
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeHUDPNG(canvas, filepath.Join(directory, name+".png")); err != nil {
		t.Fatal(err)
	}
}

func TestChatViewShowsTabsRosterAndToolBlocks(t *testing.T) {
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Fatalf("read test hostname: %q, %v", host, err)
	}
	localOS := runtime.GOOS
	if localOS == "darwin" {
		localOS = "macos"
	}
	type fleetAgent struct {
		id, name, host, state string
		origin                agent.Origin
	}
	var agents []fleetAgent
	add := func(name, provider, hostname, platform, state string) fleetAgent {
		created := fleetAgent{id: uuid.NewString(), name: name, host: hostname, state: state,
			origin: agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: provider, OS: platform}}
		agents = append(agents, created)
		return created
	}
	add("Mira Chen", "codex", host, localOS, "idle")
	claude := add("Tomas Reed", "claude", host, localOS, "idle")
	add("Ines Kaya", "antigravity", host, localOS, "busy")
	add("Jonas Wirth", "codex", "build-linux-01", "linux", "idle")
	add("Priya Nair", "claude", "build-linux-01", "linux", "busy")
	remote := add("Leo Brandt", "antigravity", "build-linux-01", "linux", "idle")
	add("Sara Holm", "codex", "ci-windows", "windows", "idle")
	add("Noor Aziz", "claude", "studio-mac", "macos", "idle")

	author := &agent.Attribution{AgentID: claude.id, DisplayName: claude.name, Origin: claude.origin}
	session := claude.origin.SessionID
	const missing = "initialize Claude stream protocol: Claude native session is missing: 1c5858c8-1fda-487f-8721-0a4138f9a597"
	type entry struct {
		event  conversation.Event
		author *agent.Attribution
	}
	starting := func(phase string) entry {
		return entry{event: conversation.Event{Kind: "state", Status: "worker_starting", Text: "Agent starting: " + phase}}
	}
	entries := []entry{
		starting("connect"), starting("checkout"), starting("preload"), starting("provider_start"),
		{event: conversation.Event{Kind: "state", Status: "worker_connected", Text: "Agent process connected"}},
		{event: conversation.Event{Kind: "user_message", SessionID: session, MessageID: "user-1", Text: "Check that the release task covers the gateway ranking change, then run the gateway tests."}},
		{event: conversation.Event{Kind: "text_delta", SessionID: session, MessageID: "assistant-1", Text: "I will read the release task first and then run the tests."}, author: author},
		{event: conversation.Event{Kind: "tool_call", SessionID: session, ToolCallID: "tool-1", Title: "mcp__amux__task_get", Data: json.RawMessage(`{"content":[{"type":"tool_use","id":"tool-1","input":{"task_id":"0b6f2a1e","include_comments":true}}]}`)}, author: author},
		{event: conversation.Event{Kind: "tool_update", SessionID: session, ToolCallID: "tool-1", Status: "completed", Data: json.RawMessage(`"{\n  \"title\": \"Release 0.18.0\",\n  \"status\": \"in_progress\",\n  \"comments\": 2\n}"`)}, author: author},
		{event: conversation.Event{Kind: "tool_call", SessionID: session, ToolCallID: "tool-2", Title: "Bash", Data: json.RawMessage(`{"content":[{"type":"tool_use","id":"tool-2","input":{"command":"go test -count=1 ./gateway/..."}}]}`)}, author: author},
		{event: conversation.Event{Kind: "tool_update", SessionID: session, ToolCallID: "tool-2", Status: "completed", Data: json.RawMessage(`"ok  \tgithub.com/nitecon/amux/gateway\t4.812s\nok  \tgithub.com/nitecon/amux/gateway/client\t2.107s"`)}, author: author},
		{event: conversation.Event{Kind: "text_delta", SessionID: session, MessageID: "assistant-2", Text: "**The release task covers the ranking change** and the gateway tests pass. See the [task](https://example.test/task).\n\n| Package | Result |\n| --- | --- |\n| `gateway` | passed |\n| `storage` | passed |\n\n- Ranking is by machine\n- Limits are per machine"}, author: author},
	}
	firstFailure := "event-" + strconv.Itoa(len(entries)+1)
	for _, delay := range []string{"2m0s", "4m0s", "8m0s", "15m0s"} {
		entries = append(entries, starting("connect"), starting("checkout"), starting("preload"), starting("provider_start"),
			entry{event: conversation.Event{Kind: "local_error", Status: "worker_failed", Text: "Agent provider_start failed: " + missing + "\nprovider stderr: No conversation found with session ID: 1c5858c8-1fda-487f-8721-0a4138f9a597"}},
			entry{event: conversation.Event{Kind: "local_error", SessionID: session, Text: "Fleet conversation stopped: " + missing + ". Retry in " + delay + ". Use amux fleet close --project demo --conversation " + claude.id + " to stop this agent chat."}})
	}
	var transcript []storage.ConversationEvent
	for i, entry := range entries {
		transcript = append(transcript, storage.ConversationEvent{ID: "event-" + strconv.Itoa(i+1), ConversationID: claude.id, Sequence: int64(i + 1), Event: entry.event, Author: entry.author})
	}

	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		next = withoutComposerNavigationStream(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/projects/demo/worker-presence":
				var presence []storage.AgentPresence
				for _, a := range agents {
					presence = append(presence, storage.AgentPresence{State: a.state, PresenceAgent: storage.PresenceAgent{ProjectIdent: "demo", Hostname: &a.host, Origin: a.origin, AgentID: &a.id}})
				}
				_ = json.NewEncoder(w).Encode(presence)
				return
			case "/v1/projects/demo/task-targets":
				var targets []storage.RegisteredTarget
				seen := time.Now().UnixMilli()
				for _, a := range agents {
					targets = append(targets, storage.RegisteredTarget{
						Agent:  &agent.Registered{ID: a.id, DisplayName: a.name, Project: "demo", Provider: a.origin.Provider, Chat: true},
						Target: storage.RegisteredTargetIdentity{Origin: a.origin, Generation: a.origin.InstanceID}, SeenAt: seen, ExpiresAt: seen + 120000,
					})
				}
				_ = json.NewEncoder(w).Encode(storage.TargetDirectory{Targets: targets})
				return
			}
			for _, a := range agents {
				chat := storage.Conversation{ID: a.id, ProjectIdent: "demo", Provider: a.origin.Provider, Owner: a.origin, Generation: 1}
				events := []storage.ConversationEvent{}
				if a.id == claude.id {
					events = transcript
				}
				chat.Watermark = int64(len(events))
				switch r.URL.Path {
				case "/v1/projects/demo/fleet-agents/" + a.id + "/conversation":
					_ = json.NewEncoder(w).Encode(storage.FleetConversation{Conversation: chat, Hostname: a.host})
					return
				case "/v1/projects/demo/conversations/" + a.id:
					_ = json.NewEncoder(w).Encode(chat)
					return
				case "/v1/projects/demo/conversations/" + a.id + "/events":
					_ = json.NewEncoder(w).Encode(events)
					return
				case "/v1/projects/demo/conversations/" + a.id + "/stream":
					conn, err := websocket.Accept(w, r, nil)
					if err != nil {
						return
					}
					defer conn.CloseNow()
					if wsjson.Write(r.Context(), conn, gatewayclient.Frame{Type: "ready", Version: 1, ConversationID: a.id, Generation: 1, Owner: &a.origin}) != nil {
						return
					}
					for {
						if _, _, err := conn.Read(r.Context()); err != nil {
							return
						}
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	b := fixture.browser
	waitBrowser(t, fixture.callbacks, func() bool { return len(b.conversationAgentTabs) == 3 && len(b.roster.agents) == 5 })
	window := fynetest.NewWindow(b.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1400, 900))
	// Tab surfaces: Codex, Claude and Antigravity for this machine.
	fynetest.Tap(tapSurfaces(b.conversationAgents)[1])
	var view *UI
	waitBrowser(t, fixture.callbacks, func() bool {
		view = b.chats[chatKey("demo", claude.id)]
		return b.selection.ProjectConversation == claude.id && view != nil && len(view.toolButtons) == 2 && len(view.systemButtons) == 2 && view.connection.Text == "Gateway connected · source"
	})
	captureChatView(t, "chat-default", window.Canvas())

	steps := []struct {
		name         string
		snapshot     string
		act          func()
		wantExpanded int
		wantCaption  string
		wantRoster   bool
	}{
		{name: "blocks start collapsed", snapshot: "chat-system-collapsed", act: func() {}, wantCaption: "Expand all", wantRoster: true},
		{name: "the startup block expands", snapshot: "chat-system-startup-expanded", act: func() { fynetest.Tap(view.systemButtons["event-1"]) }, wantExpanded: 1, wantCaption: "Expand all", wantRoster: true},
		{name: "the startup block collapses", act: func() { fynetest.Tap(view.systemButtons["event-1"]) }, wantCaption: "Expand all", wantRoster: true},
		{name: "the repeated failure expands", snapshot: "chat-system-error-expanded", act: func() { fynetest.Tap(view.systemButtons[firstFailure]) }, wantExpanded: 1, wantCaption: "Expand all", wantRoster: true},
		{name: "the repeated failure collapses", act: func() { fynetest.Tap(view.systemButtons[firstFailure]) }, wantCaption: "Expand all", wantRoster: true},
		{name: "one tool block expands", snapshot: "chat-tool-expanded", act: func() { fynetest.Tap(view.toolButtons["tool-2"]) }, wantExpanded: 1, wantCaption: "Expand all", wantRoster: true},
		{name: "expand all opens the rest", snapshot: "chat-expanded-all", act: func() { fynetest.Tap(view.expandToggle) }, wantExpanded: 4, wantCaption: "Collapse all", wantRoster: true},
		{name: "collapse all closes them", act: func() { fynetest.Tap(view.expandToggle) }, wantCaption: "Expand all", wantRoster: true},
		{name: "the toolbar button hides the roster", snapshot: "chat-roster-hidden", act: func() { fynetest.Tap(b.roster.toggle) }, wantCaption: "Expand all"},
		{name: "the toolbar button shows the roster again", act: func() { fynetest.Tap(b.roster.toggle) }, wantCaption: "Expand all", wantRoster: true},
	}
	for _, step := range steps {
		step.act()
		fixture.callbacks.pump()
		_, expanded := view.model.Blocks()
		if expanded != step.wantExpanded || view.expandToggle.Text != step.wantCaption || b.roster.pane.Visible() != step.wantRoster {
			t.Fatalf("%s\n Recv: %#v expanded, caption %#v, roster shown %#v\n Want %#v expanded, caption %#v, roster shown %#v",
				step.name, expanded, view.expandToggle.Text, b.roster.pane.Visible(), step.wantExpanded, step.wantCaption, step.wantRoster)
		}
		if step.snapshot != "" {
			captureChatView(t, step.snapshot, window.Canvas())
		}
	}

	// Network agent rows follow the machines and, on one machine, the provider
	// names: the Linux machine's Antigravity agent is first.
	fynetest.Tap(tapSurfaces(b.roster.machines)[0])
	waitBrowser(t, fixture.callbacks, func() bool {
		opened := b.chats[chatKey("demo", remote.id)]
		return b.selection.ProjectConversation == remote.id && opened != nil && opened.connection.Text == "Gateway connected · source"
	})
	if len(b.conversationAgentTabs) != 4 || !b.conversationAgentTabs[3].external || b.conversationAgentTabs[3].name != remote.name {
		t.Fatalf("external tab\n Recv: %#v\n Want a fourth tab for %#v", b.conversationAgentTabs, remote.name)
	}
	captureChatView(t, "chat-external-tab", window.Canvas())
}

func TestChatIdentityRowProvider(t *testing.T) {
	for _, tt := range []struct {
		name         string
		fallbackName bool
		want         int
	}{
		{name: "Codex \u00b7 12345678", fallbackName: true, want: 2},
		{name: "Codex \u00b7 Registered Name", want: 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			agentID := "12345678"
			identity := conversationIdentity(storage.Conversation{ID: agentID, Provider: "codex"}, []conversationAgentTab{{
				agent:        storage.AgentPresence{PresenceAgent: storage.PresenceAgent{AgentID: &agentID}},
				name:         tt.name,
				fallbackName: tt.fallbackName,
			}}, "")
			row := chatIdentityRow(identity).(*fyne.Container)
			if got := len(row.Objects); got != tt.want {
				t.Errorf("identity row elements\n Recv: %#v\n Want: %#v", got, tt.want)
			}
		})
	}
}
