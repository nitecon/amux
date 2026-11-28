package desktop

import (
	"context"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

func (b *Browser) buildConversationView(controls fyne.Theme) fyne.CanvasObject {
	history := browserPanel(container.NewBorder(browserSectionHeading("History"), nil, nil, nil, b.projectConversationList))
	historyPane := container.NewStack(container.NewGridWrap(fyne.NewSize(230, 0)), history)
	historyPane.Hide()
	b.conversationAgents = container.NewVBox()
	agents := container.NewStack(container.NewGridWrap(fyne.NewSize(200, 0)),
		browserPanel(container.NewBorder(browserSectionHeading("Agents"), nil, nil, nil, container.NewVScroll(b.conversationAgents))))
	toggle := func(view fyne.CanvasObject) {
		if view.Visible() {
			view.Hide()
		} else {
			view.Show()
		}
	}
	b.newChatButton = widget.NewButtonWithIcon("New session", theme.ContentAddIcon(), b.confirmStandaloneReset)
	b.newChatButton.Hide()
	items := container.NewHBox(widget.NewButtonWithIcon("History", theme.HistoryIcon(), func() { toggle(historyPane) }),
		widget.NewButton("Agents", func() { toggle(agents) }), layout.NewSpacer(), b.newChatButton)
	toolbar := browserPanel(container.NewThemeOverride(items, controls))
	return container.NewBorder(toolbar, b.newConversationStatus, historyPane, agents, b.standaloneChatHost)
}

func (b *Browser) refreshConversationLaunchControls() {
	if b.newChatButton != nil {
		b.newChatButton.Hide()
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
