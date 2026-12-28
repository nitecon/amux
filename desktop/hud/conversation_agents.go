package hud

import (
	"context"
	"image/color"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/storage"
)

type conversationAgentTab struct {
	agent    storage.AgentPresence
	name     string
	external bool
}

// External chats keep a warm color even while another chat is selected.
type externalChatTheme struct{ fyne.Theme }

func (t externalChatTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameForeground, theme.ColorNamePrimary:
		return color.NRGBA{R: 251, G: 146, B: 60, A: 255}
	case theme.ColorNameForegroundOnPrimary:
		return color.NRGBA{R: 30, G: 15, B: 5, A: 255}
	default:
		return t.Theme.Color(name, variant)
	}
}

// chatProviderOrder is the fixed order of this machine's chat tabs.
var chatProviderOrder = []string{"codex", "claude", "antigravity"}

// orderConversationAgentTabs keeps one tab per provider for this machine, in
// the fixed provider order, followed by the chats opened on other machines.
func orderConversationAgentTabs(tabs []conversationAgentTab) []conversationAgentTab {
	ordered := make([]conversationAgentTab, 0, len(tabs))
	order := append([]string(nil), chatProviderOrder...)
	for _, tab := range tabs {
		if !tab.external && !slices.Contains(order, tab.agent.Origin.Provider) {
			order = append(order, tab.agent.Origin.Provider)
		}
	}
	for _, provider := range order {
		for _, tab := range tabs {
			if !tab.external && tab.agent.Origin.Provider == provider {
				ordered = append(ordered, tab)
				break
			}
		}
	}
	for _, tab := range tabs {
		if tab.external {
			ordered = append(ordered, tab)
		}
	}
	return ordered
}

// conversationAgentLabel names a local chat by its provider and a chat on
// another machine as "hostname / provider".
func conversationAgentLabel(tab conversationAgentTab) string {
	provider := providerConversationLabel(tab.agent.Origin.Provider)
	if !tab.external {
		return provider
	}
	host := "unknown machine"
	if tab.agent.Hostname != nil && strings.TrimSpace(*tab.agent.Hostname) != "" {
		host = strings.TrimSpace(*tab.agent.Hostname)
	}
	return host + " / " + provider
}

func (b *Browser) refreshConversationAgentTabs() {
	b.conversationAgents.RemoveAll()
	b.conversationAgentTabs = orderConversationAgentTabs(b.conversationAgentTabs)
	for _, tab := range b.conversationAgentTabs {
		button := widget.NewButton(conversationAgentLabel(tab), func() { b.openFleetAgentConversation(tab.agent) })
		if *tab.agent.AgentID == b.selection.ProjectConversation {
			button.Importance = widget.HighImportance
		}
		var content fyne.CanvasObject = button
		if tab.external {
			content = container.NewThemeOverride(button, externalChatTheme{Theme: fyne.CurrentApp().Settings().Theme()})
		}
		b.conversationAgents.Add(content)
	}
	if len(b.conversationAgentTabs) == 0 {
		b.conversationAgents.Add(widget.NewLabel("No local agents online. Choose Other agents to chat on another machine."))
	}
}

func isLocalConversationAgent(agent storage.AgentPresence, host string) bool {
	platform := runtime.GOOS
	if platform == "darwin" {
		platform = "macos"
	}
	return host != "" && agent.Hostname != nil && strings.EqualFold(*agent.Hostname, host) && agent.Origin.OS == platform
}

func sortConversationAgents(agents []storage.AgentPresence, host string) {
	sort.SliceStable(agents, func(i, j int) bool {
		a, b := agents[i], agents[j]
		if localA, localB := isLocalConversationAgent(a, host), isLocalConversationAgent(b, host); localA != localB {
			return localA
		}
		if a.Origin.OS != b.Origin.OS {
			return a.Origin.OS < b.Origin.OS
		}
		if (a.Hostname == nil) != (b.Hostname == nil) {
			return a.Hostname != nil
		}
		if a.Hostname != nil && b.Hostname != nil && *a.Hostname != *b.Hostname {
			return *a.Hostname < *b.Hostname
		}
		if a.Origin.Provider != b.Origin.Provider {
			return a.Origin.Provider < b.Origin.Provider
		}
		return a.Origin.SessionID < b.Origin.SessionID
	})
}

func (b *Browser) loadConversationAgents(project string, generation uint64) {
	if b.conversationAgents == nil {
		return
	}
	if project == "" {
		return
	}
	b.launch(func(ctx context.Context) {
		host, _ := os.Hostname()
		agents, err := b.client.Presence(ctx, project)
		sortConversationAgents(agents, host)
		// Only chat agents get a tab. Task agents appear on their tasks.
		names, chatAgents := map[string]string{}, map[string]bool{}
		if err == nil && len(agents) > 0 {
			var registrations []storage.RegisteredTarget
			registrations, err = b.client.Targets(ctx, project)
			for _, registration := range registrations {
				if registration.Agent != nil && registration.Agent.Chat {
					chatAgents[registration.Agent.ID] = true
					names[registration.Agent.ID] = registration.Agent.DisplayName
				}
			}
		}
		b.dispatch(func() {
			if b.closing || b.selectedProject != project || b.projectConversationGeneration != generation {
				return
			}
			if err != nil {
				b.newConversationStatus.SetText("Agent list unavailable. Refresh to try again.")
				return
			}
			b.conversationAgentHost = host
			previous := b.conversationAgentTabs
			b.conversationAgentTabs = nil
			b.externalConversationAgents = make(map[string]conversationAgentTab)
			options := []string{}
			for _, agent := range agents {
				if agent.State == "gone" || agent.AgentID == nil || !chatAgents[*agent.AgentID] {
					continue
				}
				local := isLocalConversationAgent(agent, host)
				name := names[*agent.AgentID]
				if name == "" {
					name = providerConversationLabel(agent.Origin.Provider) + " · " + shortID(*agent.AgentID)
				}
				tab := conversationAgentTab{agent: agent, name: name, external: !local}
				if local {
					b.conversationAgentTabs = append(b.conversationAgentTabs, tab)
				} else {
					option := conversationAgentLabel(tab)
					if _, taken := b.externalConversationAgents[option]; taken {
						option += " · " + shortID(*agent.AgentID)
					}
					options = append(options, option)
					b.externalConversationAgents[option] = tab
					if *agent.AgentID == b.selection.ProjectConversation {
						b.conversationAgentTabs = append(b.conversationAgentTabs, tab)
						continue
					}
					for _, opened := range previous {
						if *opened.agent.AgentID == *agent.AgentID {
							b.conversationAgentTabs = append(b.conversationAgentTabs, tab)
							break
						}
					}
				}
			}
			// Keep an opened offline chat accessible; the gateway preserves its history.
			for _, opened := range previous {
				found := false
				for _, current := range b.conversationAgentTabs {
					if *current.agent.AgentID == *opened.agent.AgentID {
						found = true
						break
					}
				}
				if !found && b.chats[chatKey(project, *opened.agent.AgentID)] != nil {
					b.conversationAgentTabs = append(b.conversationAgentTabs, opened)
				}
			}
			b.externalAgentSelect.Options = options
			if len(options) == 0 {
				b.externalAgentSelect.Disable()
			} else {
				b.externalAgentSelect.Enable()
			}
			b.externalAgentSelect.Refresh()
			b.refreshConversationAgentTabs()
			// A refresh that lands while the user's own choice is still opening
			// must not replace it with the first local agent.
			opening := b.conversationOpening != 0 && b.conversationOpening == b.conversationSelection
			if b.selection.ProjectConversation == "" && !opening {
				for _, tab := range b.conversationAgentTabs {
					if !tab.external {
						b.openFleetAgentConversation(tab.agent)
						break
					}
				}
			}
		})
	})
}

func (b *Browser) openFleetAgentConversation(agent storage.AgentPresence) {
	project := b.selectedProject
	if project == "" || agent.ProjectIdent != project || agent.AgentID == nil {
		return
	}
	b.conversationSelection++
	selection := b.conversationSelection
	b.conversationOpening = selection
	b.newConversationStatus.SetText("Opening chat…")
	b.launch(func(ctx context.Context) {
		chat, err := b.client.OpenFleetConversation(ctx, project, *agent.AgentID)
		b.dispatch(func() {
			if b.conversationOpening == selection {
				b.conversationOpening = 0
			}
			if b.closing || b.selectedProject != project || b.mainView != "Chat" || b.conversationSelection != selection {
				return
			}
			if err != nil {
				b.newConversationStatus.SetText("Could not open chat: " + err.Error())
				return
			}
			chat.Conversation.FleetHostname = &chat.Hostname
			found := false
			for _, tab := range b.conversationAgentTabs {
				if *tab.agent.AgentID == *agent.AgentID {
					found = true
					break
				}
			}
			if !found {
				name := conversationOwnerName(chat.Conversation)
				for _, candidate := range b.externalConversationAgents {
					if *candidate.agent.AgentID == *agent.AgentID {
						name = candidate.name
						break
					}
				}
				b.conversationAgentTabs = append(b.conversationAgentTabs, conversationAgentTab{agent: agent, name: name, external: !isLocalConversationAgent(agent, b.conversationAgentHost)})
			}
			b.newConversationStatus.SetText("")
			b.openStandaloneConversation(chat.Conversation)
		})
	})
}
