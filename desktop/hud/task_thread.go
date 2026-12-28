package hud

import (
	"slices"
	"sort"
	"strings"

	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/storage"
)

// openTaskOutput shows a task agent's transcript with its task. Task output is
// not a chat, so it never opens in the Chat view or its history.
func (b *Browser) openTaskOutput(run storage.Conversation) {
	if run.ProjectIdent != b.selectedProject || run.TaskID == "" {
		return
	}
	if b.mainView != "Tasks" {
		b.setMainView("Tasks")
	}
	if b.selectedTask != run.TaskID {
		b.selectTask(run.TaskID)
	}
	b.openConversation(run)
}

func conversationUpdatedAt(c storage.Conversation) int64 {
	if c.UpdatedAt > 0 {
		return c.UpdatedAt
	}
	return c.CreatedAt
}

func sortTaskThreads(runs []storage.Conversation) {
	sort.SliceStable(runs, func(i, j int) bool {
		a, b := runs[i], runs[j]
		aUpdated, bUpdated := conversationUpdatedAt(a), conversationUpdatedAt(b)
		if aUpdated != bUpdated {
			return aUpdated > bUpdated
		}
		aLabel, bLabel := conversationLabel(a), conversationLabel(b)
		if aLower, bLower := strings.ToLower(aLabel), strings.ToLower(bLabel); aLower != bLower {
			return aLower < bLower
		}
		if aLabel != bLabel {
			return aLabel < bLabel
		}
		return a.ID < b.ID
	})
}

// taskOutputRuns lists the selected task's runs, most recently updated first.
func (b *Browser) taskOutputRuns(current storage.Conversation) []storage.Conversation {
	runs := append([]storage.Conversation(nil), b.conversationItems...)
	if !slices.ContainsFunc(runs, func(run storage.Conversation) bool { return run.ID == current.ID }) {
		runs = append(runs, current)
	}
	sortTaskThreads(runs)
	return runs
}

// refreshTaskOutputRuns offers one button per run when the task has several.
func (b *Browser) refreshTaskOutputRuns(current storage.Conversation) {
	b.taskOutputRunTabs.RemoveAll()
	if runs := b.taskOutputRuns(current); len(runs) > 1 {
		for _, run := range runs {
			button := widget.NewButton(conversationLabel(run), func() { b.openConversation(run) })
			if run.ID == current.ID {
				button.Importance = widget.HighImportance
			}
			b.taskOutputRunTabs.Add(button)
		}
	}
	b.taskOutputRunTabs.Refresh()
}
