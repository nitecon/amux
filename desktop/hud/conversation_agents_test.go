package hud

import (
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
	"github.com/google/uuid"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestConversationAgentsOrderLocalFirstThenByOperatingSystem(t *testing.T) {
	host := "local-host"
	localOS := runtime.GOOS
	if localOS == "darwin" {
		localOS = "macos"
	}
	makeAgent := func(id, platform string, hostname *string) storage.AgentPresence {
		return storage.AgentPresence{PresenceAgent: storage.PresenceAgent{
			Origin: agent.Origin{SessionID: id, OS: platform}, Hostname: hostname,
		}}
	}
	linuxHost, windowsHost := "linux-host", "windows-host"
	agents := []storage.AgentPresence{
		makeAgent("windows", "windows", &windowsHost),
		makeAgent("linux-unknown", "linux", nil),
		makeAgent("linux", "linux", &linuxHost),
		makeAgent("local", localOS, &host),
	}
	sortConversationAgents(agents, host)
	var order []string
	for _, agent := range agents {
		order = append(order, agent.Origin.SessionID)
	}
	if want := []string{"local", "linux", "linux-unknown", "windows"}; !slices.Equal(order, want) {
		t.Fatalf("agent order %v, want %v", order, want)
	}
}

func TestConversationAgentPickerOpensRemoteChatThroughGateway(t *testing.T) {
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Fatalf("read test hostname: %q, %v", host, err)
	}
	localOS := runtime.GOOS
	if localOS == "darwin" {
		localOS = "macos"
	}
	remoteHost := "remote-linux"
	remote := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	local := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: localOS}
	remoteID, localID := uuid.NewString(), uuid.NewString()
	// A task agent working on this machine is present but gets no chat tab.
	worker := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: localOS}
	workerID := uuid.NewString()
	registration := func(id string, origin agent.Origin, chat bool) storage.RegisteredTarget {
		seen := time.Now().UnixMilli()
		return storage.RegisteredTarget{
			Agent:  &agent.Registered{ID: id, Project: "demo", Provider: origin.Provider, Chat: chat},
			Target: storage.RegisteredTargetIdentity{Origin: origin, Generation: origin.InstanceID}, SeenAt: seen, ExpiresAt: seen + 120000,
		}
	}
	chat := storage.Conversation{ID: remoteID, ProjectIdent: "demo", Provider: remote.Provider, Owner: remote, Generation: 1}
	localChat := storage.Conversation{ID: localID, ProjectIdent: "demo", Provider: local.Provider, Owner: local, Generation: 1}
	// remoteRequests counts the requests that mutate the remote chat.
	var remoteRequests atomic.Int32
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		next = withoutComposerNavigationStream(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && strings.Contains(r.URL.Path, remoteID) {
				remoteRequests.Add(1)
			}
			switch r.URL.Path {
			case "/v1/projects/demo/worker-presence":
				_ = json.NewEncoder(w).Encode([]storage.AgentPresence{
					{State: "idle", PresenceAgent: storage.PresenceAgent{ProjectIdent: "demo", Hostname: &remoteHost, Origin: remote, AgentID: &remoteID}},
					{State: "idle", PresenceAgent: storage.PresenceAgent{ProjectIdent: "demo", Hostname: &host, Origin: local, AgentID: &localID}},
					{State: "busy", PresenceAgent: storage.PresenceAgent{ProjectIdent: "demo", Hostname: &host, Origin: worker, AgentID: &workerID}},
				})
			case "/v1/projects/demo/task-targets":
				_ = json.NewEncoder(w).Encode(storage.TargetDirectory{Targets: []storage.RegisteredTarget{
					registration(remoteID, remote, true), registration(localID, local, true), registration(workerID, worker, false),
				}})
			case "/v1/projects/demo/fleet-agents/" + remoteID + "/conversation":
				if r.Method != http.MethodPost {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				_ = json.NewEncoder(w).Encode(storage.FleetConversation{Conversation: chat, Hostname: remoteHost})
			case "/v1/projects/demo/fleet-agents/" + localID + "/conversation":
				_ = json.NewEncoder(w).Encode(storage.FleetConversation{Conversation: localChat, Hostname: host})
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	b := fixture.browser
	b.clientConfigPath = t.TempDir() // A managed desktop normally routes local chats through this config.
	if b.mainView != "Chat" {
		t.Fatalf("default view = %q, want Chat", b.mainView)
	}
	waitBrowser(t, fixture.callbacks, func() bool {
		return b.selection.ProjectConversation == localChat.ID && len(b.roster.agents) == 1
	})
	if len(b.conversationAgentTabs) != 1 || b.conversationAgentTabs[0].external {
		t.Fatal("expected one automatic local agent tab")
	}
	localUI := b.chats[chatKey("demo", localChat.ID)]
	localUI.composer.SetText("Keep this draft")
	machines := rosterMachines(b.roster.agents, "")
	if len(machines) != 1 || machines[0].host != remoteHost || machines[0].platform != "linux" || len(machines[0].agents) != 1 {
		t.Fatalf("network agents\n Recv: %#v\n Want one agent on %#v", machines, remoteHost)
	}
	if b.roster.count.Text != "1" || !b.roster.pane.Visible() {
		t.Fatalf("roster count %q, visible %v; want 1 and shown", b.roster.count.Text, b.roster.pane.Visible())
	}
	if tabs := tapSurfaces(b.conversationAgents); len(tabs) != 1 {
		t.Fatalf("tab surfaces\n Recv: %#v\n Want %#v", len(tabs), 1)
	}
	fynetest.Tap(tapSurfaces(b.roster.machines)[0])
	waitBrowser(t, fixture.callbacks, func() bool { return b.selection.ProjectConversation == chat.ID })
	opened := b.chats[chatKey(chat.ProjectIdent, chat.ID)]
	if opened == nil || opened.client != b.client {
		t.Fatal("remote chat did not use the gateway transport")
	}
	if len(b.conversationAgentTabs) != 2 || !b.conversationAgentTabs[1].external || !b.newChatButton.Visible() {
		t.Fatal("network agent did not open a persistent external agent tab")
	}
	fleetChat := chat
	fleetChat.FleetHostname = &remoteHost
	identity := conversationIdentity(fleetChat, b.conversationAgentTabs, b.conversationAgentHost)
	if want := (chatIdentity{name: "Codex · " + shortID(remoteID), provider: "codex", host: remoteHost, platform: "linux", external: true, fallbackName: true}); identity != want {
		t.Fatalf("external chat identity\n Recv: %#v\n Want %#v", identity, want)
	}
	if opened.identity.Objects[0] == fyne.CanvasObject(opened.heading) {
		t.Fatal("external chat header does not show the agent identity")
	}
	opened.composer.SetText("Remote draft")
	window := fynetest.NewWindow(b.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1280, 820))
	captureHUDState(t, "chat-external", window.Canvas())
	b.loadProjectConversations()
	waitBrowser(t, fixture.callbacks, func() bool { return !b.projectConversationsLoading && len(b.conversationAgentTabs) == 2 })
	if b.selection.ProjectConversation != chat.ID || opened.composer.Text != "Remote draft" {
		t.Fatal("presence refresh changed the selected chat or draft")
	}
	// Tab surfaces: the local tab, the external tab and its close control.
	fynetest.Tap(tapSurfaces(b.conversationAgents)[0])
	waitBrowser(t, fixture.callbacks, func() bool { return b.selection.ProjectConversation == localChat.ID })
	if b.chats[chatKey("demo", localChat.ID)] != localUI || localUI.composer.Text != "Keep this draft" {
		t.Fatal("switching subtabs replaced the cached local chat or its draft")
	}
	// Clicking the agent again focuses its tab instead of opening a second one.
	fynetest.Tap(tapSurfaces(b.roster.machines)[0])
	waitBrowser(t, fixture.callbacks, func() bool { return b.selection.ProjectConversation == chat.ID })
	if len(b.conversationAgentTabs) != 2 {
		t.Fatalf("tabs after focusing an open agent\n Recv: %#v\n Want %#v", len(b.conversationAgentTabs), 2)
	}
	// Closing the external tab only removes the tab.
	remoteRequests.Store(0)
	fynetest.Tap(tapSurfaces(b.conversationAgents)[2])
	waitBrowser(t, fixture.callbacks, func() bool { return b.selection.ProjectConversation == localChat.ID })
	b.loadProjectConversations()
	waitBrowser(t, fixture.callbacks, func() bool { return !b.projectConversationsLoading })
	fixture.callbacks.wait(200*time.Millisecond, func() bool { return false })
	if len(b.conversationAgentTabs) != 1 || b.conversationAgentTabs[0].external || len(b.roster.agents) != 1 {
		t.Fatalf("after close: %d tabs, %d network agents; want 1 and 1", len(b.conversationAgentTabs), len(b.roster.agents))
	}
	if b.chats[chatKey(chat.ProjectIdent, chat.ID)] != opened || opened.composer.Text != "Remote draft" {
		t.Fatal("closing the tab discarded the chat or its draft")
	}
	if got := remoteRequests.Load(); got != 0 {
		t.Fatalf("gateway requests for the closed chat\n Recv: %#v\n Want %#v", got, 0)
	}
}

func TestConversationAgentTabsFollowProviderOrder(t *testing.T) {
	tab := func(provider, host string, external bool) conversationAgentTab {
		id := provider + "@" + host
		return conversationAgentTab{agent: storage.AgentPresence{PresenceAgent: storage.PresenceAgent{
			Origin: agent.Origin{Provider: provider}, Hostname: &host, AgentID: &id,
		}}, external: external}
	}
	tests := []struct {
		name string
		tabs []conversationAgentTab
		want []string
	}{
		{name: "no agents", want: []string{}},
		{name: "all providers", tabs: []conversationAgentTab{tab("antigravity", "here", false), tab("claude", "here", false), tab("codex", "here", false)}, want: []string{"Codex", "Claude", "Agy"}},
		{name: "only providers with a local chat agent", tabs: []conversationAgentTab{tab("antigravity", "here", false), tab("codex", "here", false)}, want: []string{"Codex", "Agy"}},
		{name: "one tab per provider", tabs: []conversationAgentTab{tab("claude", "here", false), tab("claude", "here", false)}, want: []string{"Claude"}},
		{name: "other machines follow local tabs", tabs: []conversationAgentTab{tab("codex", "remote", true), tab("claude", "here", false), tab("claude", "remote", true)}, want: []string{"Claude", "remote / Codex", "remote / Claude"}},
		{name: "unregistered provider stays reachable", tabs: []conversationAgentTab{tab("future", "here", false), tab("claude", "here", false)}, want: []string{"Claude", "future"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := []string{}
			for _, ordered := range orderConversationAgentTabs(tt.tabs) {
				label := providerConversationLabel(ordered.agent.Origin.Provider)
				if ordered.external {
					label = agentHostname(ordered.agent) + " / " + label
				}
				got = append(got, label)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("orderConversationAgentTabs()\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}

func TestConversationAgentRefreshKeepsTabTheUserIsOpening(t *testing.T) {
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Fatalf("read test hostname: %q, %v", host, err)
	}
	localOS := runtime.GOOS
	if localOS == "darwin" {
		localOS = "macos"
	}
	codex := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: localOS}
	claude := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: localOS}
	codexID, claudeID := uuid.NewString(), uuid.NewString()
	registration := func(id string, origin agent.Origin) storage.RegisteredTarget {
		seen := time.Now().UnixMilli()
		return storage.RegisteredTarget{
			Agent:  &agent.Registered{ID: id, Project: "demo", Provider: origin.Provider, Chat: true},
			Target: storage.RegisteredTargetIdentity{Origin: origin, Generation: origin.InstanceID}, SeenAt: seen, ExpiresAt: seen + 120000,
		}
	}
	// Opening a chat stays in flight until the test releases it.
	release := make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	var directories atomic.Int32
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		next = withoutComposerNavigationStream(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/projects/demo/worker-presence":
				_ = json.NewEncoder(w).Encode([]storage.AgentPresence{
					{State: "idle", PresenceAgent: storage.PresenceAgent{ProjectIdent: "demo", Hostname: &host, Origin: claude, AgentID: &claudeID}},
					{State: "idle", PresenceAgent: storage.PresenceAgent{ProjectIdent: "demo", Hostname: &host, Origin: codex, AgentID: &codexID}},
				})
			case "/v1/projects/demo/task-targets":
				directories.Add(1)
				_ = json.NewEncoder(w).Encode(storage.TargetDirectory{Targets: []storage.RegisteredTarget{registration(codexID, codex), registration(claudeID, claude)}})
			case "/v1/projects/demo/fleet-agents/" + codexID + "/conversation":
				<-release
				_ = json.NewEncoder(w).Encode(storage.FleetConversation{Conversation: storage.Conversation{ID: codexID, ProjectIdent: "demo", Provider: "codex", Owner: codex, Generation: 1}, Hostname: host})
			case "/v1/projects/demo/fleet-agents/" + claudeID + "/conversation":
				<-release
				_ = json.NewEncoder(w).Encode(storage.FleetConversation{Conversation: storage.Conversation{ID: claudeID, ProjectIdent: "demo", Provider: "claude", Owner: claude, Generation: 1}, Hostname: host})
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	t.Cleanup(open)
	b := fixture.browser
	waitBrowser(t, fixture.callbacks, func() bool { return len(b.conversationAgentTabs) == 2 })
	tabs := []string{providerConversationLabel(b.conversationAgentTabs[0].agent.Origin.Provider), providerConversationLabel(b.conversationAgentTabs[1].agent.Origin.Provider)}
	if want := []string{"Codex", "Claude"}; !slices.Equal(tabs, want) {
		t.Fatalf("local tabs\n Recv: %#v\n Want %#v", tabs, want)
	}
	// The first local agent is opening automatically when the user picks Claude.
	fynetest.Tap(tapSurfaces(b.conversationAgents)[1])
	// A periodic refresh lands before either chat has opened.
	loaded := directories.Load()
	b.loadConversationAgents(b.selectedProject, b.projectConversationGeneration, false)
	waitBrowser(t, fixture.callbacks, func() bool { return directories.Load() > loaded })
	fixture.callbacks.wait(200*time.Millisecond, func() bool { return false })
	open()
	if !fixture.callbacks.wait(5*time.Second, func() bool { return b.selection.ProjectConversation != "" }) {
		t.Fatal("no chat opened")
	}
	fixture.callbacks.wait(200*time.Millisecond, func() bool { return false })
	if b.selection.ProjectConversation != claudeID {
		t.Fatalf("opened chat\n Recv: %#v\n Want %#v", b.selection.ProjectConversation, claudeID)
	}
}

// tapSurfaces lists the tappable surfaces below an object in drawing order. A
// surface's own content follows it, so a tab comes before its close control.
func tapSurfaces(object fyne.CanvasObject) []*tapSurface {
	var found []*tapSurface
	switch node := object.(type) {
	case *tapSurface:
		found = append(append(found, node), tapSurfaces(node.content)...)
	case *fyne.Container:
		for _, child := range node.Objects {
			found = append(found, tapSurfaces(child)...)
		}
	}
	return found
}

func TestAgentTabsOpenFocusAndClose(t *testing.T) {
	tab := func(id string, external bool) conversationAgentTab {
		return conversationAgentTab{agent: storage.AgentPresence{PresenceAgent: storage.PresenceAgent{AgentID: &id}}, external: external}
	}
	ids := func(tabs []conversationAgentTab) []string {
		got := []string{}
		for _, tab := range tabs {
			got = append(got, *tab.agent.AgentID)
		}
		return got
	}
	local := []conversationAgentTab{tab("codex", false), tab("claude", false)}
	withRemotes := append(slices.Clone(local), tab("remote-a", true), tab("remote-b", true), tab("remote-c", true))
	tests := []struct {
		name     string
		tabs     []conversationAgentTab
		open     string
		close    string
		selected string
		want     []string
		wantNext string
	}{
		{name: "opening a network agent adds its tab last", tabs: local, open: "remote-a", want: []string{"codex", "claude", "remote-a"}},
		{name: "opening an open agent keeps one tab", tabs: withRemotes, open: "remote-b", want: []string{"codex", "claude", "remote-a", "remote-b", "remote-c"}},
		{name: "closing a background tab keeps the selection", tabs: withRemotes, close: "remote-b", selected: "codex", want: []string{"codex", "claude", "remote-a", "remote-c"}},
		{name: "closing the selected tab selects the tab before it", tabs: withRemotes, close: "remote-c", selected: "remote-c", want: []string{"codex", "claude", "remote-a", "remote-b"}, wantNext: "remote-b"},
		{name: "closing the first external tab selects the next one", tabs: withRemotes, close: "remote-a", selected: "remote-a", want: []string{"codex", "claude", "remote-b", "remote-c"}, wantNext: "remote-b"},
		{name: "closing the last external tab selects the first local tab", tabs: append(slices.Clone(local), tab("remote-a", true)), close: "remote-a", selected: "remote-a", want: []string{"codex", "claude"}, wantNext: "codex"},
		{name: "closing the only tab selects nothing", tabs: []conversationAgentTab{tab("remote-a", true)}, close: "remote-a", selected: "remote-a", want: []string{}},
		{name: "a local tab cannot be closed", tabs: withRemotes, close: "codex", selected: "codex", want: []string{"codex", "claude", "remote-a", "remote-b", "remote-c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, next := tt.tabs, ""
			if tt.open != "" {
				got = openAgentTab(got, tab(tt.open, true))
			}
			if tt.close != "" {
				var agent *storage.AgentPresence
				if got, agent = closeAgentTab(got, tt.close, tt.selected); agent != nil {
					next = *agent.AgentID
				}
			}
			if !slices.Equal(ids(got), tt.want) || next != tt.wantNext {
				t.Errorf("tabs and next selection\n Recv: %#v, %#v\n Want %#v, %#v", ids(got), next, tt.want, tt.wantNext)
			}
		})
	}
}

func TestConversationAgentRefreshPreservesUserOpenAfterFailedAutoOpen(t *testing.T) {
	for _, tt := range []struct {
		name     string
		external bool
	}{
		{name: "local tab"},
		{name: "external roster", external: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host, err := os.Hostname()
			if err != nil {
				t.Fatal(err)
			}
			localOS := runtime.GOOS
			if localOS == "darwin" {
				localOS = "macos"
			}
			firstID, chosenID := uuid.NewString(), uuid.NewString()
			first := storage.AgentPresence{State: "busy", PresenceAgent: storage.PresenceAgent{
				ProjectIdent: "demo", Hostname: &host, AgentID: &firstID,
				Origin: agent.Origin{SessionID: "a-first", OS: localOS, Provider: "codex"},
			}}
			chosen := storage.AgentPresence{State: "idle", PresenceAgent: storage.PresenceAgent{
				ProjectIdent: "demo", Hostname: &host, AgentID: &chosenID,
				Origin: agent.Origin{SessionID: "b-chosen", OS: localOS, Provider: "claude"},
			}}
			if tt.external {
				remoteHost := "remote-host"
				chosen.Hostname = &remoteHost
			}
			// The first local agent sorts before the chosen one and its auto-open fails.
			var autoOpens atomic.Int32
			entered, release := make(chan struct{}, 1), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
				next = withoutComposerNavigationStream(next)
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/v1/projects/demo/worker-presence":
						_ = json.NewEncoder(w).Encode([]storage.AgentPresence{first, chosen})
					case "/v1/projects/demo/task-targets":
						seen := time.Now().UnixMilli()
						_ = json.NewEncoder(w).Encode(storage.TargetDirectory{Targets: []storage.RegisteredTarget{
							{Agent: &agent.Registered{ID: firstID, Project: "demo", Provider: "codex", Chat: true}, Target: storage.RegisteredTargetIdentity{Origin: first.Origin, Generation: "first"}, SeenAt: seen, ExpiresAt: seen + 120000},
							{Agent: &agent.Registered{ID: chosenID, Project: "demo", Provider: "claude", Chat: true}, Target: storage.RegisteredTargetIdentity{Origin: chosen.Origin, Generation: "chosen"}, SeenAt: seen, ExpiresAt: seen + 120000},
						}})
					case "/v1/projects/demo/fleet-agents/" + firstID + "/conversation":
						autoOpens.Add(1)
						http.Error(w, "agent is unavailable", http.StatusConflict)
					case "/v1/projects/demo/fleet-agents/" + chosenID + "/conversation":
						entered <- struct{}{}
						select {
						case <-release:
						case <-r.Context().Done():
							return
						}
						_ = json.NewEncoder(w).Encode(storage.FleetConversation{
							Conversation: storage.Conversation{ID: chosenID, ProjectIdent: "demo", Provider: "claude", Owner: chosen.Origin, Generation: 1},
							Hostname:     *chosen.Hostname,
						})
					default:
						next.ServeHTTP(w, r)
					}
				})
			})
			defer unblock()
			b := fixture.browser
			waitBrowser(t, fixture.callbacks, func() bool {
				return strings.HasPrefix(b.newConversationStatus.Text, "Could not open chat:")
			})
			failedStatus := b.newConversationStatus.Text
			wantTabs := 2
			if tt.external {
				wantTabs = 1
			}
			refresh := func() {
				t.Helper()
				b.conversationAgentTabs = nil
				b.refreshOnUI()
				waitBrowser(t, fixture.callbacks, func() bool {
					return len(b.conversationAgentTabs) == wantTabs && !b.projectLoading
				})
			}
			refresh()
			if got := autoOpens.Load(); got != 1 || b.newConversationStatus.Text != failedStatus {
				t.Fatalf("refresh after failure: opens = %d, status = %q; want 1, %q", got, b.newConversationStatus.Text, failedStatus)
			}
			// Queue a project load, then select before its presence callback runs.
			b.loadProjectConversations()
			if tt.external {
				fynetest.Tap(tapSurfaces(b.roster.machines)[0])
			} else {
				fynetest.Tap(tapSurfaces(b.conversationAgents)[1])
			}
			waitBrowser(t, fixture.callbacks, func() bool {
				select {
				case <-entered:
					return true
				default:
					return false
				}
			})
			selection := b.conversationSelection
			refresh()
			if b.conversationSelection != selection || autoOpens.Load() != 1 {
				t.Fatalf("refresh replaced pending user open: selection = %d, want %d; auto-opens = %d, want 1", b.conversationSelection, selection, autoOpens.Load())
			}
			unblock()
			waitBrowser(t, fixture.callbacks, func() bool { return b.selection.ProjectConversation == chosenID })
		})
	}
}
