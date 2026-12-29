package hud

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/storage"
)

var issueColumns = []struct {
	title string
	width float32
}{{"Project", 160}, {"Blocked tasks", 110}, {"Delegated from", 180}, {"Oldest waiting", 120}, {"Why", 380}, {"Last runner seen", 220}}

// issuesView holds the cross-project table of projects whose delegated tasks
// no machine can run. The gateway decides what is listed.
type issuesView struct {
	items []storage.ProjectIssues
	// selected is the project whose blocked tasks are listed under the table.
	selected string
	// cell is the table cell the user selected for that project.
	cell    *widget.TableCellID
	loading bool
	status  *widget.Label
	table   *widget.Table
	tasks   *fyne.Container
	content fyne.CanvasObject
}

func (b *Browser) newIssuesView() *issuesView {
	view := &issuesView{status: widget.NewLabel("Loading issues…"), tasks: container.NewVBox()}
	view.status.Wrapping = fyne.TextWrapWord
	view.table = widget.NewTableWithHeaders(
		func() (int, int) { return len(view.items), len(issueColumns) },
		func() fyne.CanvasObject {
			label := widget.NewLabel("")
			label.Truncation = fyne.TextTruncateEllipsis
			return label
		},
		func(id widget.TableCellID, cell fyne.CanvasObject) {
			if id.Row < len(view.items) {
				cell.(*widget.Label).SetText(issueRow(view.items[id.Row], time.Now())[id.Col])
			}
		})
	view.table.ShowHeaderColumn = false
	view.table.UpdateHeader = func(id widget.TableCellID, cell fyne.CanvasObject) {
		if id.Row < 0 && id.Col >= 0 && id.Col < len(issueColumns) {
			cell.(*widget.Label).SetText(issueColumns[id.Col].title)
		}
	}
	for column, spec := range issueColumns {
		view.table.SetColumnWidth(column, spec.width)
	}
	view.table.OnSelected = func(id widget.TableCellID) {
		if id.Row >= 0 && id.Row < len(view.items) {
			view.selected, view.cell = view.items[id.Row].ProjectIdent, &id
			b.renderIssueTasks()
		}
	}
	// The task list scrolls in its own pane so a long list never crowds out the table.
	split := container.NewVSplit(view.table, container.NewVScroll(view.tasks))
	split.Offset = .6
	view.content = container.NewBorder(container.NewVBox(browserSectionHeading("ISSUES"), view.status), nil, nil, nil, split)
	return view
}

func issuesButtonLabel(count int) string {
	if count == 0 {
		return "Issues"
	}
	return fmt.Sprintf("Issues · %d", count)
}

// issueAge says how long ago a millisecond timestamp was.
func issueAge(at int64, now time.Time) string {
	age := now.Sub(time.UnixMilli(at))
	switch {
	case age < time.Minute:
		return "<1m"
	case age < time.Hour:
		return fmt.Sprintf("%dm", int(age/time.Minute))
	case age < 24*time.Hour:
		return fmt.Sprintf("%dh", int(age/time.Hour))
	}
	return fmt.Sprintf("%dd", int(age/(24*time.Hour)))
}

// issueRow renders one project's cells in the order of issueColumns.
func issueRow(project storage.ProjectIssues, now time.Time) []string {
	var sources []string
	seen := map[string]bool{}
	oldest, why := "", ""
	for i, task := range project.Tasks {
		if !seen[task.SourceProjectIdent] {
			seen[task.SourceProjectIdent] = true
			sources = append(sources, task.SourceProjectIdent)
		}
		if i == 0 {
			oldest, why = issueAge(task.CreatedAt, now), task.Reason
		} else if task.Reason != why {
			why = "several"
		}
	}
	runner := "never"
	if project.LastRunnerSeenAt != nil {
		runner = issueAge(*project.LastRunnerSeenAt, now) + " ago"
		if project.LastRunnerHostname != nil {
			runner = *project.LastRunnerHostname + " · " + runner
		}
	}
	return []string{project.ProjectIdent, fmt.Sprint(len(project.Tasks)), strings.Join(sources, ", "), oldest, why, runner}
}

func (b *Browser) refreshIssues() {
	if b.issues == nil || b.issues.loading || b.client == nil {
		return
	}
	b.issues.loading = b.launch(func(ctx context.Context) {
		items, err := b.client.TaskIssues(ctx)
		b.dispatch(func() {
			b.issues.loading = false
			if b.closing {
				return
			}
			b.issues.items = items
			b.applyIssuesButton()
			b.renderIssues()
			if err != nil {
				b.issues.status.SetText("Issues unavailable: " + err.Error())
			}
		})
	})
}

// applyIssuesButton keeps the button orange while any project is listed, on
// every main view including Issues itself.
func (b *Browser) applyIssuesButton() {
	button := b.mainViewButtons["Issues"]
	if button == nil || b.issues == nil {
		return
	}
	count := len(b.issues.items)
	button.SetText(issuesButtonLabel(count))
	switch {
	case count > 0:
		button.Importance = widget.WarningImportance
	case b.mainView == "Issues":
		button.Importance = widget.HighImportance
	default:
		button.Importance = widget.MediumImportance
	}
	button.Refresh()
}

func (b *Browser) renderIssues() {
	view := b.issues
	switch len(view.items) {
	case 0:
		view.status.SetText("No delegated task is waiting for a runner.")
	case 1:
		view.status.SetText("1 project has delegated tasks that no machine can run. Select it to list them.")
	default:
		view.status.SetText(fmt.Sprintf("%d projects have delegated tasks that no machine can run, longest waiting first. Select one to list its tasks.", len(view.items)))
	}
	view.table.Refresh()
	// The table selects by cell index. A project still on its row keeps its cell
	// and the viewport; selecting again would scroll the table back to it.
	row := slices.IndexFunc(view.items, func(project storage.ProjectIssues) bool { return project.ProjectIdent == view.selected })
	switch {
	case row < 0:
		view.selected, view.cell = "", nil
		view.table.UnselectAll()
	case view.cell != nil && view.cell.Row != row:
		moved := widget.TableCellID{Row: row, Col: view.cell.Col}
		view.table.UnselectAll()
		view.table.Select(moved)
		return
	}
	b.renderIssueTasks()
}

// renderIssueTasks lists the selected project's blocked tasks; each opens its
// task in that project.
func (b *Browser) renderIssueTasks() {
	view := b.issues
	view.tasks.RemoveAll()
	for _, project := range view.items {
		if project.ProjectIdent != view.selected {
			continue
		}
		view.tasks.Add(browserSectionHeading("BLOCKED TASKS IN " + strings.ToUpper(project.ProjectIdent)))
		now := time.Now()
		for _, task := range project.Tasks {
			button := widget.NewButton(strings.Join([]string{task.Title, "from " + task.SourceProjectIdent, issueAge(task.CreatedAt, now), task.Reason}, " · "), func() {
				b.openTaskFromProject(project.ProjectIdent, task.TaskID)
			})
			button.Alignment = widget.ButtonAlignLeading
			view.tasks.Add(button)
		}
	}
	view.tasks.Refresh()
}
