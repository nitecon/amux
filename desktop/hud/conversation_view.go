package hud

import (
	"context"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/storage"
)

// buildConversationView lays out Chat: the toolbar, the agent tabs and the open
// conversation in the center, History on the left and Network Agents on the
// right.
func (b *Browser) buildConversationView(controls fyne.Theme) fyne.CanvasObject {
	history := browserPanel(container.NewBorder(browserSectionHeading("History"), nil, nil, nil, b.projectConversationList))
	historyPane := container.NewStack(container.NewGridWrap(fyne.NewSize(230, 0)), history)
	historyPane.Hide()
	b.conversationAgents = container.New(layout.NewCustomPaddedHBoxLayout(6))
	b.roster = newAgentRoster(b.openFleetAgentConversation)
	b.roster.show(nil, "")
	b.newChatButton = widget.NewButtonWithIcon("New session", theme.ContentAddIcon(), b.confirmStandaloneReset)
	b.newChatButton.Hide()
	historyButton := widget.NewButtonWithIcon("History", theme.HistoryIcon(), func() {
		if historyPane.Visible() {
			historyPane.Hide()
		} else {
			historyPane.Show()
		}
	})
	// The roster button draws its own accent, so it stays outside the toolbar theme.
	items := container.NewBorder(nil, nil, nil, container.NewCenter(b.roster.toggle),
		container.NewThemeOverride(container.NewHBox(historyButton, layout.NewSpacer(), b.newChatButton), controls))
	toolbar := container.NewStack(canvas.NewRectangle(chatPanel), container.New(layout.NewCustomPaddedLayout(4, 4, 10, 10), items))
	tabs := container.NewStack(canvas.NewRectangle(chatBackground), container.New(layout.NewCustomPaddedLayout(6, 6, 10, 10), container.NewHScroll(b.conversationAgents)))
	top := container.New(layout.NewCustomPaddedVBoxLayout(0), toolbar, widget.NewSeparator(), tabs, widget.NewSeparator())
	center := container.NewBorder(top, b.newConversationStatus, nil, nil, b.standaloneChatHost)
	return container.NewStack(canvas.NewRectangle(chatBackground), container.NewBorder(nil, nil, historyPane, b.roster.pane, center))
}

// chatIdentity describes the agent of the open conversation for its header.
type chatIdentity struct {
	name, provider, host, platform string
	external, fallbackName         bool
}

// conversationIdentity names a fleet conversation's agent from its tab, or
// from the conversation's owner when no tab is open for it. The agent is
// external unless it runs on localHost.
func conversationIdentity(chat storage.Conversation, tabs []conversationAgentTab, localHost string) chatIdentity {
	identity := chatIdentity{name: conversationOwnerName(chat), provider: chat.Provider, host: conversationHostname(chat), platform: chat.Owner.OS}
	identity.external = !strings.EqualFold(identity.host, strings.TrimSpace(localHost))
	for _, tab := range tabs {
		if *tab.agent.AgentID == chat.ID {
			identity.name, identity.platform, identity.external = tab.name, tab.agent.Origin.OS, tab.external
			identity.fallbackName = tab.fallbackName
			break
		}
	}
	return identity
}

// chatIdentityRow draws the provider icon, the agent's name, its provider and
// the machine it runs on, tinted indigo for another machine.
func chatIdentityRow(identity chatIdentity) fyne.CanvasObject {
	accent, accentText := chatCyan, chatCyanText
	if identity.external {
		accent, accentText = chatIndigo, chatIndigoText
	}
	row := container.New(layout.NewCustomPaddedHBoxLayout(8),
		container.NewCenter(chatIcon(providerIcon(identity.provider), 16)),
		container.NewCenter(chatText(identity.name, 13, chatBright, fyne.TextStyle{Bold: true})))
	if !identity.fallbackName {
		row.Add(
			container.NewCenter(chatText("·", 13, chatDim, fyne.TextStyle{})))
		row.Add(
			container.NewCenter(chatText(providerConversationLabel(identity.provider), 11, chatBody, fyne.TextStyle{Monospace: true})))
	}
	if identity.host != "" {
		row.Add(container.NewCenter(chatChip(platformIcon(identity.platform), identity.host, accentText, tint(accent, 31), tint(accent, 82))))
	}
	return row
}

func (b *Browser) refreshConversationLaunchControls() {
	if b.newChatButton != nil {
		b.newChatButton.Hide()
		for _, tab := range b.conversationAgentTabs {
			if *tab.agent.AgentID == b.selection.ProjectConversation {
				b.newChatButton.Show()
				return
			}
		}
		for _, thread := range b.projectConversationItems {
			if thread.ID == b.selection.ProjectConversation && thread.TaskID == "" && thread.FleetHostname != nil {
				b.newChatButton.Show()
				return
			}
		}
	}
}

func (b *Browser) confirmStandaloneReset() {
	project, id := b.selectedProject, b.selection.ProjectConversation
	if project == "" || id == "" {
		return
	}
	canvas := fyne.CurrentApp().Driver().CanvasForObject(b.newChatButton)
	if canvas == nil {
		return
	}
	var prompt *widget.PopUp
	title := widget.NewLabel("Start a new session?")
	message := widget.NewLabel("The gateway will permanently clear this agent’s conversation.")
	start := widget.NewButton("Start new session", func() {
		prompt.Hide()
		b.launch(func(ctx context.Context) {
			thread, err := b.client.Conversation(ctx, project, id)
			if err == nil {
				err = b.client.ResetFleetConversation(ctx, project, id, thread.Generation)
			}
			b.dispatch(func() {
				if err != nil && project == b.selectedProject && id == b.selection.ProjectConversation {
					b.newConversationStatus.SetText("Start new session: " + err.Error())
				}
			})
		})
	})
	cancel := widget.NewButton("Cancel", func() { prompt.Hide() })
	prompt = widget.NewModalPopUp(settingsCard(container.NewVBox(title, message, container.NewHBox(cancel, start))), canvas)
	prompt.Show()
}
