package hud

import (
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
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
	if !strings.Contains(option, remoteHost) || !strings.Contains(option, "External") {
		t.Fatalf("remote option does not identify the machine: %q", option)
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
	if !strings.Contains(warmTab.Text, "External") || !strings.Contains(warmTab.Text, remoteHost) {
		t.Fatalf("external tab lacks text cues: %q", warmTab.Text)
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
