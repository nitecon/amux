package hud

import (
	"context"
	"fmt"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	"github.com/google/uuid"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
)

type approvalNotice struct {
	run     storage.WorkerRun
	title   string
	options []conversation.PermissionOption
	resolve func(context.Context, string, string) error
}

type approvalKey struct {
	project, conversation, request string
}

func approvalNotification(project, provider, title string) *fyne.Notification {
	title = strings.TrimSpace(title)
	if title == "" {
		title = "Agent requests approval"
	}
	return fyne.NewNotification("Approval needed: "+title, project+" · "+providerConversationLabel(provider)+" · Open Events to review")
}

func (b *Browser) refreshApprovalNotices() {
	if b.mainViewButtons["Events"] != nil {
		label := "Events"
		if len(b.approvalNotices) > 0 {
			count := len(b.approvalNotices)
			label = fmt.Sprintf("Events · %d approval", count)
			if count != 1 {
				label += "s"
			}
			b.mainViewButtons["Events"].Importance = widget.HighImportance
		} else {
			b.mainViewButtons["Events"].Importance = widget.MediumImportance
		}
		b.mainViewButtons["Events"].SetText(label)
	}
	if b.approvalBanner != nil {
		b.approvalBanner.RemoveAll()
		if len(b.approvalNotices) == 0 {
			b.approvalBanner.Hide()
		} else {
			count := len(b.approvalNotices)
			var first approvalNotice
			for _, notice := range b.approvalNotices {
				first = notice
				break
			}
			title := strings.TrimSpace(first.title)
			if title == "" {
				title = "Agent requests approval"
			}
			message := fmt.Sprintf("%d approval", count)
			if count != 1 {
				message += "s"
			}
			message += " need your review · " + first.run.Project + " · " + title
			label := widget.NewLabel(message)
			label.Wrapping = fyne.TextWrapWord
			var action *widget.Button
			if count == 1 {
				action = widget.NewButton("Open conversation", func() { b.openApprovalConversation(first) })
			} else {
				action = widget.NewButton("Review approvals", func() { b.setMainView("Events") })
			}
			b.approvalBanner.Add(container.NewBorder(nil, nil, nil, action, label))
			b.approvalBanner.Show()
		}
		if b.approvalWatchUnavailable {
			warning := widget.NewLabel("Approval notifications unavailable. Reconnecting to the local client…")
			warning.Wrapping = fyne.TextWrapWord
			warning.Importance = widget.WarningImportance
			b.approvalBanner.Add(warning)
			b.approvalBanner.Show()
		}
	}
	if b.approvalRows == nil {
		return
	}
	b.approvalRows.RemoveAll()
	if len(b.approvalNotices) == 0 {
		return
	}
	b.approvalRows.Add(browserSectionHeading("NEEDS APPROVAL"))
	for key, notice := range b.approvalNotices {
		label := widget.NewLabel(notice.run.Project + " · " + providerConversationLabel(notice.run.Owner.Provider) + " · " + notice.title)
		label.Wrapping = fyne.TextWrapWord
		open := widget.NewButton("Open conversation", func() { b.openApprovalConversation(notice) })
		actions := container.NewHBox(open)
		for _, option := range notice.options {
			actions.Add(widget.NewButton(option.Name, func() {
				b.launch(func(ctx context.Context) {
					if err := notice.resolve(ctx, key.request, option.ID); err != nil {
						b.dispatch(func() { b.browserStatus.SetText("Approval response failed: " + err.Error()) })
					}
				})
			}))
		}
		b.approvalRows.Add(container.NewBorder(nil, nil, nil, actions, label))
	}
}

func (b *Browser) openApprovalConversation(notice approvalNotice) {
	open := func(chat storage.Conversation) {
		if b.selectedProject != chat.ProjectIdent {
			b.selectProject(chat.ProjectIdent)
		}
		if chat.TaskID != "" {
			b.selectTask(chat.TaskID)
			b.openTaskThread(chat)
			return
		}
		b.setMainView("Conversations")
		b.openStandaloneConversation(chat)
	}
	b.launch(func(ctx context.Context) {
		chat, err := b.client.Conversation(ctx, notice.run.Project, notice.run.ConversationID)
		b.dispatch(func() {
			if b.closing {
				return
			}
			if err != nil || chat == nil {
				b.browserStatus.SetText("Approval conversation is unavailable.")
				return
			}
			open(*chat)
		})
	})
}

func (b *Browser) watchServerApprovals(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		projects, err := b.client.Projects(ctx)
		var pending []storage.ConversationApproval
		if err == nil {
			for _, project := range projects {
				if project.ArchivedAt != nil {
					continue
				}
				var approvals []storage.ConversationApproval
				approvals, err = b.client.ConversationApprovals(ctx, project.Ident)
				if err != nil {
					break
				}
				pending = append(pending, approvals...)
			}
		}
		if ctx.Err() != nil {
			return
		}
		b.dispatch(func() { b.applyServerApprovals(pending, err) })
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (b *Browser) applyServerApprovals(pending []storage.ConversationApproval, err error) {
	if b.closing {
		return
	}
	b.approvalWatchUnavailable = err != nil
	if err == nil {
		if b.approvalNotices == nil {
			b.approvalNotices = make(map[approvalKey]approvalNotice)
		}
		unseen := make(map[approvalKey]bool, len(pending))
		for _, approval := range pending {
			event := approval.Event
			key := approvalKey{approval.Project, event.ConversationID, event.ID}
			unseen[key] = true
			if _, ok := b.approvalNotices[key]; ok {
				continue
			}
			title := strings.TrimSpace(event.Event.Title)
			if title == "" {
				title = "Agent requests approval"
			}
			b.approvalNotices[key] = approvalNotice{
				run:   storage.WorkerRun{Project: approval.Project, ConversationID: event.ConversationID, Owner: approval.Owner},
				title: title, options: event.Event.Options,
				resolve: func(ctx context.Context, _, option string) error {
					return b.client.Enqueue(ctx, approval.Project, event.ConversationID, uuid.NewString(), conversation.Command{
						Kind: "permission", PermissionEventID: event.ID, OptionID: option,
					})
				},
			}
			if app := fyne.CurrentApp(); app != nil {
				app.SendNotification(approvalNotification(approval.Project, approval.Owner.Provider, title))
			}
		}
		for key := range b.approvalNotices {
			if !unseen[key] {
				delete(b.approvalNotices, key)
			}
		}
	}
	b.refreshApprovalNotices()
}
