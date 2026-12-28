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
				})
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

func TestConversationAgentRefreshPreservesUserOpenAfterFailedAutoOpen(t *testing.T) {
	for _, tt := range []struct {
		name     string
		external bool
	}{
		{name: "local tab"},
		{name: "external picker", external: true},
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
				Origin: agent.Origin{SessionID: "b-chosen", OS: localOS, Provider: "codex"},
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
							Conversation: storage.Conversation{ID: chosenID, ProjectIdent: "demo", Provider: "codex", Owner: chosen.Origin, Generation: 1},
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
				b.externalAgentSelect.SetSelected(b.externalAgentSelect.Options[0])
			} else {
				fynetest.Tap(b.conversationAgents.Objects[1].(*widget.Button))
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
