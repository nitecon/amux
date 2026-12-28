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
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/storage"
)

type conversationAgentTab struct {
	agent        storage.AgentPresence
	name         string
	fallbackName bool
	external     bool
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

// openAgentTab adds a tab unless its agent already has one.
func openAgentTab(tabs []conversationAgentTab, tab conversationAgentTab) []conversationAgentTab {
	if slices.ContainsFunc(tabs, func(open conversationAgentTab) bool { return *open.agent.AgentID == *tab.agent.AgentID }) {
		return tabs
	}
	return append(tabs, tab)
}

// closeAgentTab removes the tab of a chat on another machine; this machine's
// tabs cannot be closed. When the closed tab was the selected chat, next is the
// agent to show instead: the tab before it among the other machines' tabs, or
// else this machine's first tab.
func closeAgentTab(tabs []conversationAgentTab, id, selected string) (remaining []conversationAgentTab, next *storage.AgentPresence) {
	index := slices.IndexFunc(tabs, func(tab conversationAgentTab) bool { return tab.external && *tab.agent.AgentID == id })
	if index < 0 {
		return tabs, nil
	}
	remaining = slices.Delete(slices.Clone(tabs), index, index+1)
	if selected != id || len(remaining) == 0 {
		return remaining, nil
	}
	fallback := 0
	if external := slices.IndexFunc(remaining, func(tab conversationAgentTab) bool { return tab.external }); external >= 0 {
		fallback = max(external, index-1)
	}
	return remaining, &remaining[fallback].agent
}

func (b *Browser) refreshConversationAgentTabs() {
	b.conversationAgents.RemoveAll()
	b.conversationAgentTabs = orderConversationAgentTabs(b.conversationAgentTabs)
	selected := b.selection.ProjectConversation
	var external []fyne.CanvasObject
	for _, tab := range b.conversationAgentTabs {
		if tab.external {
			external = append(external, b.agentTab(tab, selected))
		} else {
			b.conversationAgents.Add(b.agentTab(tab, selected))
		}
	}
	if len(external) == len(b.conversationAgentTabs) {
		b.conversationAgents.Add(container.NewCenter(chatText("No local agents online.", 11, chatDim, fyne.TextStyle{Italic: true})))
	}
	divider := canvas.NewRectangle(chatBorderStrong)
	divider.SetMinSize(fyne.NewSize(1, 20))
	b.conversationAgents.Add(container.NewCenter(divider))
	if len(external) == 0 {
		external = append(external, container.NewCenter(chatText("Open an agent from Network Agents to chat on another machine", 11, chatDim, fyne.TextStyle{Italic: true})))
	}
	for _, tab := range external {
		b.conversationAgents.Add(tab)
	}
	b.conversationAgents.Refresh()
	b.roster.show(b.conversationAgentTabs, selected)
}

// agentTab draws a chat tab: the provider's icon, the agent's name and a chip
// with the provider, or with the machine for a chat on another machine. Only
// the tabs of other machines can be closed.
func (b *Browser) agentTab(tab conversationAgentTab, selected string) *tapSurface {
	id := *tab.agent.AgentID
	fill, stroke, name := color.Color(chatPanel), color.Color(chatBorder), chatMuted
	chip := chatChip(nil, providerConversationLabel(tab.agent.Origin.Provider), chatDim, chatBackground, color.Transparent)
	if tab.external {
		name = chatBody
		chip = chatChip(nil, shorten(agentHostname(tab.agent), 24), chatIndigoText, tint(chatIndigo, 38), tint(chatIndigo, 64))
	}
	if id == selected {
		fill, stroke, name = chatCard, tint(chatCyan, 128), chatBright
		if tab.external {
			fill, stroke = tint(chatIndigo, 38), tint(chatIndigo, 140)
		} else {
			chip = chatChip(nil, providerConversationLabel(tab.agent.Origin.Provider), chatBody, chatRaised, color.Transparent)
		}
	}
	dot := color.Color(chatDim)
	switch tab.agent.State {
	case "busy":
		dot = chatAmber
	case "idle":
		dot = chatEmerald
	}
	content := container.New(layout.NewCustomPaddedHBoxLayout(7),
		container.NewCenter(chatIcon(providerIcon(tab.agent.Origin.Provider), 14)),
		container.NewCenter(chatText(shorten(tab.name, 24), 12, name, fyne.TextStyle{})),
		container.NewCenter(chip), chatDot(dot, 6))
	if tab.external {
		content.Add(container.NewCenter(newTapSurface(canvas.NewRectangle(color.Transparent), chatIcon(theme.CancelIcon(), 13), func() { b.closeConversationAgentTab(id) })))
	}
	return newTapSurface(chatSurface(fill, stroke, 6), container.New(layout.NewCustomPaddedLayout(6, 6, 10, 8), content),
		func() { b.openFleetAgentConversation(tab.agent) })
}

// closeConversationAgentTab closes the tab of a chat on another machine. The
// conversation stays on the gateway, its agent stays in Network Agents and
// opening it again resumes the same chat.
func (b *Browser) closeConversationAgentTab(id string) {
	selected := b.selection.ProjectConversation
	var next *storage.AgentPresence
	b.conversationAgentTabs, next = closeAgentTab(b.conversationAgentTabs, id, selected)
	if selected == id {
		// Clearing the selection keeps the next agent refresh from reopening the tab.
		b.selection.ProjectConversation = ""
		b.conversationSelection++
		b.persist()
		b.standaloneChatHost.Objects = []fyne.CanvasObject{widget.NewLabel("Choose an agent above to start chatting, or open a conversation from History.")}
		b.standaloneChatHost.Refresh()
		b.refreshConversationLaunchControls()
	}
	b.refreshConversationAgentTabs()
	if next != nil {
		b.openFleetAgentConversation(*next)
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

func (b *Browser) loadConversationAgents(project string, generation uint64, autoOpen bool) {
	if b.conversationAgents == nil {
		return
	}
	if project == "" {
		return
	}
	selection := b.conversationSelection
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
			b.roster.agents = nil
			for _, agent := range agents {
				if agent.State == "gone" || agent.AgentID == nil || !chatAgents[*agent.AgentID] {
					continue
				}
				local := isLocalConversationAgent(agent, host)
				name := names[*agent.AgentID]
				fallbackName := name == ""
				if fallbackName {
					name = providerConversationLabel(agent.Origin.Provider) + " · " + shortID(*agent.AgentID)
				}
				tab := conversationAgentTab{agent: agent, name: name, fallbackName: fallbackName, external: !local}
				if local {
					b.conversationAgentTabs = append(b.conversationAgentTabs, tab)
				} else {
					b.roster.agents = append(b.roster.agents, tab)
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
			b.refreshConversationAgentTabs()
			// Only a project load may auto-open, and a newer user selection takes priority.
			opening := b.conversationOpening != 0 && b.conversationOpening == b.conversationSelection
			if autoOpen && b.conversationSelection == selection && b.selection.ProjectConversation == "" && !opening {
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
			tab := conversationAgentTab{agent: agent, name: conversationOwnerName(chat.Conversation), external: !isLocalConversationAgent(agent, b.conversationAgentHost)}
			for _, candidate := range b.roster.agents {
				if *candidate.agent.AgentID == *agent.AgentID {
					tab.name = candidate.name
					tab.fallbackName = candidate.fallbackName
					break
				}
			}
			b.conversationAgentTabs = openAgentTab(b.conversationAgentTabs, tab)
			b.newConversationStatus.SetText("")
			b.openStandaloneConversation(chat.Conversation)
		})
	})
}
