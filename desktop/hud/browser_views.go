package hud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
)

func (b *Browser) setMainView(name string) {
	page := b.mainViews[name]
	if page == nil {
		return
	}
	b.mainView = name
	if name != "Checkout" {
		b.selection.MainView = name
		b.persist()
	}
	b.mainContent.Objects = []fyne.CanvasObject{page}
	b.mainContent.Refresh()
	for label, button := range b.mainViewButtons {
		button.Importance = widget.MediumImportance
		if label == name {
			button.Importance = widget.HighImportance
		}
		button.Refresh()
	}
	b.applyQuestionsButton()
	b.refreshMainView()
}

func (b *Browser) refreshMainView() {
	switch b.mainView {
	case "Board":
		b.taskBoard.refresh()
	case "Chat":
		b.loadProjectConversations()
	case "Events":
		b.loadEventView()
	case "Alerts":
		b.loadAlertsView()
	case "Questions":
		b.renderQuestions()
		b.refreshQuestions()
	case "Git":
		b.refreshWorktreeStatus()
	}
}

func providerConversationLabel(id string) string {
	if provider, ok := providers.Lookup(id); ok {
		return provider.Label()
	}
	return id
}

var defaultChatProviders = [...]string{"claude", "codex", "antigravity"}

func (b *Browser) setGatewayReconnecting(reconnecting bool) {
	if b.navigationReconnecting == reconnecting {
		return
	}
	b.navigationReconnecting = reconnecting
	if reconnecting {
		b.headerGateway.SetText("Gateway: reconnecting…\nThis machine: unavailable")
	} else {
		b.headerGateway.SetText("Gateway: connected\nRefreshing presence…")
	}
	b.shell.Refresh()
}

func (b *Browser) applyHeaderPresence(summary storage.PresenceSummary, err error) {
	if b.navigationReconnecting {
		return
	}
	previous := b.headerGateway.Text
	defer func() {
		if b.headerGateway.Text != previous {
			b.shell.Refresh()
		}
	}()
	if err != nil {
		b.headerGateway.SetText("Gateway: unavailable\nThis machine: unavailable")
		return
	}
	platforms := strings.Join(summary.OS, ", ")
	if platforms != "" {
		platforms = " · " + platforms
	}
	machine := "This machine: counts not reported by gateway"
	if summary.ThisMachine != nil {
		machine = fmt.Sprintf("This machine: %d agents · %d busy · %d idle", summary.ThisMachine.Agents, summary.ThisMachine.Active, summary.ThisMachine.Idle)
	}
	b.headerGateway.SetText(fmt.Sprintf("Gateway: connected · %d machines%s · %d agents · %d busy · %d idle\n%s",
		summary.Machines, platforms, summary.Agents, summary.Active, summary.Idle, machine))
}

func (b *Browser) loadProjectConversations() {
	b.projectConversationGeneration++
	generation, project := b.projectConversationGeneration, b.selectedProject
	if b.conversationAgentProject != project {
		b.conversationAgentProject = project
		b.conversationAgentTabs = nil
		if b.conversationAgents != nil {
			b.conversationAgents.RemoveAll()
		}
		b.externalConversationAgents = nil
		if b.externalAgentSelect != nil {
			b.externalAgentSelect.Options = nil
			b.externalAgentSelect.Disable()
		}
	}
	b.loadConversationAgents(project, generation, true)
	b.projectConversationItems = nil
	b.conversationHistory = nil
	b.projectConversationsLoading = false
	b.projectConversationList.Refresh()
	if project == "" {
		return
	}
	b.projectConversationsLoading = true
	if !b.launch(func(ctx context.Context) {
		var items []storage.Conversation
		var err error
		for after := ""; ; {
			var page []storage.Conversation
			page, err = b.client.ProjectConversations(ctx, project, after, browserConversationPage)
			items = append(items, page...)
			if err != nil || len(page) < browserConversationPage {
				break
			}
			after = page[len(page)-1].ID
		}
		b.dispatch(func() {
			if project != b.selectedProject || generation != b.projectConversationGeneration {
				return
			}
			b.projectConversationsLoading = false
			if err != nil {
				var response *gatewayclient.HTTPError
				message := "Conversations unavailable: " + err.Error()
				if errors.As(err, &response) && response.Status == http.StatusNotFound {
					message = "This gateway does not expose the Conversations API."
				}
				if b.selection.ProjectConversation == "" {
					b.standaloneChatHost.Objects = []fyne.CanvasObject{widget.NewLabel(message)}
					b.standaloneChatHost.Refresh()
				} else {
					b.newConversationStatus.SetText(message)
				}
				return
			}
			sortTaskThreads(items)
			b.conversationHistory = items
			b.projectConversationItems = items
			b.projectConversationList.Refresh()
			if b.selection.ProjectConversation != "" {
				for _, chat := range items {
					if chat.ID == b.selection.ProjectConversation {
						b.openStandaloneConversation(chat)
						break
					}
				}
			}
		})
	}) {
		b.projectConversationsLoading = false
	}
}

func (b *Browser) openStandaloneConversation(chat storage.Conversation) {
	if chat.ProjectIdent != b.selectedProject {
		return
	}
	if child := b.chatForConversation(chat); child != nil {
		b.selection.ProjectConversation = chat.ID
		b.persist()
		if b.conversationAgents != nil {
			b.refreshConversationAgentTabs()
		}
		content := child.Content()
		if chat.FleetHostname != nil {
			identity := conversationOwnerName(chat) + " · " + providerConversationLabel(chat.Provider)
			for _, tab := range b.conversationAgentTabs {
				if *tab.agent.AgentID == chat.ID {
					// An agent without a display name is already named "<Provider> · <short id>".
					if identity = tab.name; !strings.HasPrefix(tab.name, providerConversationLabel(chat.Provider)+" · ") {
						identity += " · " + providerConversationLabel(chat.Provider)
					}
					if tab.external {
						identity += " · External"
					} else {
						identity += " · This machine"
					}
					break
				}
			}
			if *chat.FleetHostname != "" {
				identity += " · " + *chat.FleetHostname
			}
			child.heading.SetText(identity)
		} else if chat.TaskID != "" {
			content = container.NewBorder(b.taskThreadHeader(chat), nil, nil, nil, content)
		}
		b.refreshConversationLaunchControls()
		b.standaloneChatHost.Objects = []fyne.CanvasObject{content}
		b.standaloneChatHost.Refresh()
	}
}

func (b *Browser) loadEventView() {
	project := b.selectedProject
	host := b.mainViews["Events"].(*fyne.Container)
	b.approvalRows = container.NewVBox()
	b.refreshApprovalNotices()
	host.Objects = []fyne.CanvasObject{container.NewVScroll(container.NewVBox(b.approvalRows, widget.NewLabel("Loading events…")))}
	host.Refresh()
	b.launch(func(ctx context.Context) {
		events, err := b.client.TaskEvents(ctx, project)
		b.dispatch(func() {
			if project != b.selectedProject || b.mainView != "Events" {
				return
			}
			rows := container.NewVBox(b.approvalRows, browserSectionHeading("EVENTS"))
			if err != nil {
				rows.Add(widget.NewLabel("Events unavailable: " + err.Error()))
			} else if len(events) == 0 {
				rows.Add(widget.NewLabel("No recent events."))
			}
			for _, event := range events {
				var task struct{ Title string }
				_ = json.Unmarshal(event.Task, &task)
				rows.Add(widget.NewLabel(event.Kind + " · " + task.Title))
			}
			host.Objects = []fyne.CanvasObject{container.NewVScroll(rows)}
			host.Refresh()
		})
	})
}

// Review notices use the durable task journal so a navigation reconnect or
// periodic refresh can pick up events that the desktop did not see live.
func (b *Browser) refreshReviewNotices(project string) {
	if b.reviewNoticesLoading {
		return
	}
	cursor, initialized := b.reviewNoticeCursors[project]
	var after *int64
	if initialized {
		after = &cursor
	}
	b.reviewNoticesLoading = b.launch(func(ctx context.Context) {
		events, err := b.client.TaskEventsAfter(ctx, project, after)
		b.dispatch(func() {
			b.reviewNoticesLoading = false
			if err != nil || b.closing {
				return
			}
			if b.reviewNoticeCursors == nil {
				b.reviewNoticeCursors = make(map[string]int64)
			}
			for _, event := range events {
				if event.ID <= b.reviewNoticeCursors[project] {
					continue
				}
				b.reviewNoticeCursors[project] = event.ID
				if !initialized || event.Kind != "task_user_review" {
					continue
				}
				var task struct{ Title string }
				if app := fyne.CurrentApp(); app != nil && json.Unmarshal(event.Task, &task) == nil && task.Title != "" {
					app.SendNotification(fyne.NewNotification("Task ready for review", project+" · "+task.Title))
				}
			}
			if len(events) == 0 {
				b.reviewNoticeCursors[project] = cursor
			}
		})
	})
}

func (b *Browser) loadAlertsView() {
	project := b.selectedProject
	b.showCheckoutAlerts(project, b.checkoutItems)
	b.alertItems = nil
	b.alertList.Refresh()
	if project == "" {
		b.alertStatus.SetText("Select a project to view alerts.")
		return
	}
	b.alertStatus.SetText("Loading alerts…")
	b.launch(func(ctx context.Context) {
		checkouts, err := b.client.Checkouts(ctx)
		b.dispatch(func() {
			if err == nil && project == b.selectedProject && b.mainView == "Alerts" {
				b.showCheckoutAlerts(project, checkouts)
			}
		})
	})
	b.launch(func(ctx context.Context) {
		result, err := b.client.ListProjectMessageThreads(ctx, project, gatewayclient.ProjectMessageListQuery{State: "unresolved"})
		b.dispatch(func() {
			if project != b.selectedProject || b.mainView != "Alerts" {
				return
			}
			if err != nil {
				b.alertStatus.SetText("Alerts unavailable: " + err.Error())
				return
			}
			b.alertItems = result.Threads
			b.alertStatus.SetText(fmt.Sprintf("%d unresolved threads shown", len(b.alertItems)))
			b.alertList.Refresh()
		})
	})
}

func (b *Browser) showCheckoutAlerts(project string, checkouts []storage.CheckoutOverview) {
	b.checkoutAlert.Hide()
	for _, checkout := range checkouts {
		if checkout.Ident == project && len(checkout.UnavailableHosts) > 0 {
			b.checkoutAlert.SetText("Checkout reported unavailable on " + strings.Join(checkout.UnavailableHosts, ", ") + ".")
			b.checkoutAlert.Show()
			return
		}
	}
}
