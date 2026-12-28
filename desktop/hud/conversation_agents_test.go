package hud

import (
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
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
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		next = withoutComposerNavigationStream(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		return b.selection.ProjectConversation == localChat.ID && len(b.externalAgentSelect.Options) == 1
	})
	if len(b.conversationAgentTabs) != 1 || b.conversationAgentTabs[0].external {
		t.Fatal("expected one automatic local agent tab")
	}
	localUI := b.chats[chatKey("demo", localChat.ID)]
	localUI.composer.SetText("Keep this draft")
	option := b.externalAgentSelect.Options[0]
	if want := remoteHost + " / Codex"; option != want {
		t.Fatalf("remote option\n Recv: %#v\n Want %#v", option, want)
	}
	if local := b.conversationAgents.Objects[0].(*widget.Button).Text; local != "Codex" {
		t.Fatalf("local tab\n Recv: %#v\n Want %#v", local, "Codex")
	}
	b.externalAgentSelect.SetSelected(option)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selection.ProjectConversation == chat.ID })
	opened := b.chats[chatKey(chat.ProjectIdent, chat.ID)]
	if opened == nil || opened.client != b.client {
		t.Fatal("remote chat did not use the gateway transport")
	}
	if len(b.conversationAgentTabs) != 2 || !b.conversationAgentTabs[1].external || !b.newChatButton.Visible() {
		t.Fatal("remote dropdown did not open a persistent external agent tab")
	}
	warmTab := b.conversationAgents.Objects[1].(*container.ThemeOverride).Content.(*widget.Button)
	if want := remoteHost + " / Codex"; warmTab.Text != want {
		t.Fatalf("external tab\n Recv: %#v\n Want %#v", warmTab.Text, want)
	}
	if theme.ColorForWidget(theme.ColorNamePrimary, warmTab) == theme.ColorForWidget(theme.ColorNamePrimary, b.conversationAgents.Objects[0].(*widget.Button)) {
		t.Fatal("external tab does not use a distinct color")
	}
	if want := "Codex · " + shortID(remoteID) + " · External · " + remoteHost; opened.heading.Text != want {
		t.Fatalf("external chat heading\n Recv: %#v\n Want %#v", opened.heading.Text, want)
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
	fynetest.Tap(b.conversationAgents.Objects[0].(*widget.Button))
	waitBrowser(t, fixture.callbacks, func() bool { return b.selection.ProjectConversation == localChat.ID })
	if b.chats[chatKey("demo", localChat.ID)] != localUI || localUI.composer.Text != "Keep this draft" {
		t.Fatal("switching subtabs replaced the cached local chat or its draft")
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
				got = append(got, conversationAgentLabel(ordered))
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
	waitBrowser(t, fixture.callbacks, func() bool { return len(b.conversationAgents.Objects) == 2 })
	tabs := []string{b.conversationAgents.Objects[0].(*widget.Button).Text, b.conversationAgents.Objects[1].(*widget.Button).Text}
	if want := []string{"Codex", "Claude"}; !slices.Equal(tabs, want) {
		t.Fatalf("local tabs\n Recv: %#v\n Want %#v", tabs, want)
	}
	// The first local agent is opening automatically when the user picks Claude.
	fynetest.Tap(b.conversationAgents.Objects[1].(*widget.Button))
	// A periodic refresh lands before either chat has opened.
	loaded := directories.Load()
	b.loadConversationAgents(b.selectedProject, b.projectConversationGeneration)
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
