package hud

import (
	"context"
	"fmt"
	"image/color"
	"slices"
	"sort"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/storage"
)

type taskBoardLane struct {
	title    string
	statuses []string
	list     *widget.List
	heading  *canvas.Text
	items    []storage.TaskSummary
	cards    map[string]*taskBoardCard
}

type taskBoardCard struct {
	widget.BaseWidget
	board   *taskBoard
	content fyne.CanvasObject
	task    storage.TaskSummary
	last    fyne.Position
}

func newTaskBoardCard(board *taskBoard) *taskBoardCard {
	c := &taskBoardCard{board: board}
	c.ExtendBaseWidget(c)
	return c
}

func (c *taskBoardCard) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(c.content)
}

func (c *taskBoardCard) Dragged(e *fyne.DragEvent) { c.last = e.AbsolutePosition }
func (c *taskBoardCard) DragEnd()                  { c.board.drop(c.task, c.last) }

type taskBoard struct {
	browser *Browser
	content fyne.CanvasObject
	message *widget.Label
	// schedules lists the project's scheduled tasks above the lanes. The open
	// one shows its editor under its row.
	schedules *fyne.Container
	// scheduleView scrolls the schedule rows and the open editor, so a long
	// list never pushes a row or Save schedule out of the window.
	scheduleView   *container.Scroll
	scheduleItems  []storage.TaskSchedule
	machines       []storage.TaskMachineCapacity
	openSchedule   string
	scheduleEditor *scheduleEditor
	lanes          []*taskBoardLane
	project        string
	loading        bool
	generation     uint64
	readGeneration uint64
	writePending   bool
}

func newTaskBoard(b *Browser) *taskBoard {
	board := &taskBoard{browser: b, message: widget.NewLabel(""), schedules: container.NewVBox()}
	board.scheduleEditor = newScheduleEditor(b)
	board.scheduleView = container.NewVScroll(board.schedules)
	board.scheduleView.Hide()
	lanes := []taskBoardLane{
		{title: "Active", statuses: []string{browserStatusInProgress, browserStatusStalled, browserStatusTodo}},
		{title: "Blocked / User Review", statuses: browserTaskStatuses(browserStatusUserReview)},
		{title: "Complete", statuses: browserTaskStatuses(browserStatusCompleted)},
	}
	columns := container.NewGridWithColumns(len(lanes))
	cardLists := cardListTheme{Theme: fyne.CurrentApp().Settings().Theme()}
	for i := range lanes {
		lane := &lanes[i]
		lane.cards = make(map[string]*taskBoardCard)
		lane.list = widget.NewList(func() int { return len(lane.items) }, func() fyne.CanvasObject {
			parent := widget.NewLabel("")
			parent.Truncation = fyne.TextTruncateEllipsis
			parent.SizeName = theme.SizeNameCaptionText
			content := container.NewBorder(nil, parent, nil, nil, taskCardTitle())
			card := newTaskBoardCard(board)
			card.content = container.NewStack(browserCardSurface(), container.NewPadded(content))
			return card
		}, func(id widget.ListItemID, object fyne.CanvasObject) {
			if id >= len(lane.items) {
				return
			}
			task := lane.items[id]
			boardCard := object.(*taskBoardCard)
			if boardCard.task.ID != "" {
				delete(lane.cards, boardCard.task.ID)
			}
			boardCard.task = task
			lane.cards[task.ID] = boardCard
			card := updateBrowserListCard(boardCard.content, task.ID == b.selectedTask)
			browserCardObject(card, 0).(*fyne.Container).Objects[0].(*widget.Label).SetText(task.Title)
			parent := browserCardObject(card, 1).(*widget.Label)
			caption := browserStatusLabel(task.Status) + delegationCaption(task.DelegatedFromProjectIdent, task.DelegatedToProjectIdent)
			if task.WaitingOnUser {
				caption = waitingOnUserLabel + " · " + caption
			} else if task.QueueReason != "" {
				caption += " · " + task.QueueReason
			}
			caption += scheduledCaption(task.Reporter, task.CreatedAt)
			if task.Parent != nil {
				caption += " · Subtask of " + task.Parent.Title
			}
			parent.SetText(caption)
		})
		lane.list.HideSeparators = true
		lane.list.OnSelected = func(id widget.ListItemID) {
			if id >= len(lane.items) || b.selectedProject != board.project {
				return
			}
			taskID := lane.items[id].ID
			lane.list.UnselectAll()
			b.openTaskFromProject(board.project, taskID)
		}
		board.lanes = append(board.lanes, lane)
		lane.heading = browserSectionHeading(lane.title)
		lane.heading.Color = taskStatusColor(lane.statuses[0])
		columns.Add(browserPanel(container.NewBorder(lane.heading, nil, nil, nil, container.NewThemeOverride(lane.list, cardLists))))
	}
	board.content = container.NewBorder(container.NewVBox(board.message, board.scheduleView), nil, nil, nil, columns)
	return board
}

func (board *taskBoard) drop(task storage.TaskSummary, position fyne.Position) {
	b := board.browser
	// A read in flight must not discard the drop: background refreshes start at
	// any time, and the readGeneration bump below supersedes that read.
	if board.writePending || board.project == "" || b.selectedProject != board.project {
		return
	}
	var target *taskBoardLane
	for _, lane := range board.lanes {
		pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(lane.list)
		size := lane.list.Size()
		if position.X >= pos.X && position.X <= pos.X+size.Width && position.Y >= pos.Y && position.Y <= pos.Y+size.Height {
			target = lane
			break
		}
	}
	if target == nil {
		return
	}
	if target.statuses[0] == browserStatusUserReview && task.Status != browserStatusUserReview {
		if task.Status != browserStatusTodo && task.Status != browserStatusInProgress {
			board.message.SetText("Only queued or active tasks can be sent to user review.")
			board.message.Show()
			return
		}
		b.openTaskFromProject(board.project, task.ID)
		b.taskWorkflow.requestReviewActionFocus()
		board.message.SetText("Add a specific review request, then choose Send to user review.")
		board.message.Show()
		return
	}
	destination := task.Status
	if destination == browserStatusUserReview || destination == browserStatusDone {
		destination = browserStatusTodo
	}
	if !containsStatus(target.statuses, destination) {
		destination = target.statuses[0]
	}
	if len(target.statuses) > 1 {
		closest := float32(1e9)
		for _, row := range target.items {
			if row.ID == task.ID {
				continue
			}
			card := target.cards[row.ID]
			if card == nil {
				continue
			}
			pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(card)
			distance := absFloat(position.Y - (pos.Y + card.Size().Height/2))
			if distance < closest {
				closest, destination = distance, row.Status
			}
		}
	}
	order := make([]string, 0, len(target.items)+1)
	insertAt := len(target.items)
	for _, row := range target.items {
		if row.ID == task.ID {
			continue
		}
		if row.Status == destination {
			rowCard := target.cards[row.ID]
			if rowCard != nil {
				rowPos := fyne.CurrentApp().Driver().AbsolutePositionForObject(rowCard)
				if position.Y < rowPos.Y+rowCard.Size().Height/2 && insertAt == len(target.items) {
					insertAt = len(order)
				}
			}
			order = append(order, row.ID)
		}
	}
	if insertAt > len(order) {
		insertAt = len(order)
	}
	order = append(order, "")
	copy(order[insertAt+1:], order[insertAt:])
	order[insertAt] = task.ID
	project, generation := board.project, board.generation
	board.writePending = true
	board.readGeneration++
	board.loading = false
	started := b.launch(func(ctx context.Context) {
		rows, err := b.client.ReorderTasks(ctx, project, destination, task.ID, order)
		b.dispatch(func() {
			if board.generation != generation || board.project != project || b.selectedProject != project {
				board.writePending = false
				board.refresh()
				return
			}
			board.writePending = false
			if err != nil {
				board.message.SetText("Task move failed: " + err.Error())
				board.message.Show()
				return
			}
			board.applyReorderAcknowledgement(task.ID, rows)
		})
	})
	if !started {
		board.writePending = false
		board.refresh()
	}
}

func (board *taskBoard) applyReorderAcknowledgement(movedID string, rows []storage.TaskSummary) {
	replaced := make(map[string]bool, len(rows)+1)
	replaced[movedID] = true
	for _, row := range rows {
		replaced[row.ID] = true
	}
	items := make([]storage.TaskSummary, 0)
	for _, lane := range board.lanes {
		for _, row := range lane.items {
			if !replaced[row.ID] {
				items = append(items, row)
			}
		}
	}
	items = append(items, rows...)
	board.setItems(items)
	board.message.Hide()
}

func containsStatus(statuses []string, status string) bool {
	for _, candidate := range statuses {
		if candidate == status {
			return true
		}
	}
	return false
}

func absFloat(value float32) float32 {
	if value < 0 {
		return -value
	}
	return value
}

func taskStatusColor(status string) color.Color {
	switch status {
	case browserStatusInProgress:
		return theme.PrimaryColor()
	case browserStatusUserReview, browserStatusStalled:
		return theme.WarningColor()
	case browserStatusDone:
		return theme.SuccessColor()
	default:
		return theme.ForegroundColor()
	}
}

func (b *Browser) openTaskFromProject(project, taskID string) {
	if b.selectedProject != project {
		b.selectProject(project)
	}
	if b.selection.Status != browserStatusAll || b.selection.TaskFilter != "" || (b.taskSearch != nil && b.taskSearch.Text != "") {
		b.selectStatus(browserStatusAll)
	}
	b.setMainView("Tasks")
	b.selectTask(taskID)
}

func (b *Browser) showTaskSubtasks(children []storage.Task, err error) {
	b.taskSubtasks.RemoveAll()
	if err != nil || len(children) == 0 {
		return
	}
	b.taskSubtasks.Add(browserSectionHeading("SUBTASKS"))
	for _, child := range children {
		button := widget.NewButton(child.Title+" · "+browserStatusLabel(child.Status), func() {
			b.openTaskFromProject(child.ProjectIdent, child.ID)
		})
		button.Alignment = widget.ButtonAlignLeading
		b.taskSubtasks.Add(button)
	}
}

func (board *taskBoard) refresh() {
	b := board.browser
	project := b.selectedProject
	if board.project != project {
		board.project = project
		board.generation++
		board.readGeneration++
		board.loading = false
		board.openSchedule = ""
		board.showSchedules(nil, nil)
		board.setItems(nil)
		board.message.SetText("Select a project to view its tasks.")
		board.message.Show()
	}
	if project == "" || board.loading || board.writePending {
		return
	}
	generation := board.generation
	board.readGeneration++
	readGeneration := board.readGeneration
	board.loading = b.launch(func(ctx context.Context) {
		items, err := b.client.Tasks(ctx, project, browserTaskStatuses(browserStatusAll))
		items = collapseScheduledRuns(items)
		// A gateway that cannot list schedules shows the board without them.
		schedules, _ := b.client.TaskSchedules(ctx, project)
		machines, _ := b.client.TaskMachineTargets(ctx, project)
		b.dispatch(func() {
			if b.closing || generation != board.generation || readGeneration != board.readGeneration || project != b.selectedProject {
				return
			}
			board.loading = false
			if err != nil {
				board.message.SetText("Task board unavailable: " + err.Error())
				board.message.Show()
				return
			}
			board.message.Hide()
			board.setItems(items)
			board.showSchedules(schedules, machines)
		})
	})
}

func (board *taskBoard) setItems(items []storage.TaskSummary) {
	byStatus := make(map[string][]storage.TaskSummary)
	for _, task := range items {
		byStatus[task.Status] = append(byStatus[task.Status], task)
	}
	for _, lane := range board.lanes {
		wasEmpty := len(lane.items) == 0
		lane.items = nil
		for _, status := range lane.statuses {
			rows := byStatus[status]
			sort.SliceStable(rows, func(i, j int) bool {
				if rows[i].Rank != rows[j].Rank {
					return rows[i].Rank < rows[j].Rank
				}
				return rows[i].Title < rows[j].Title
			})
			lane.items = append(lane.items, rows...)
		}
		lane.heading.Text = fmt.Sprintf("%s · %d", lane.title, len(lane.items))
		lane.heading.Refresh()
		if wasEmpty || len(lane.items) == 0 {
			// An emptied list keeps its old scroll position; start it from the top.
			lane.list.ScrollToTop()
		}
		lane.list.Refresh()
	}
}

func delegationCaption(from, to *string) string {
	caption := ""
	if from != nil && *from != "" {
		caption += " · Delegated from " + *from
	}
	if to != nil && *to != "" {
		caption += " · Delegated to " + *to
	}
	return caption
}

func (b *Browser) showTaskDelegation(task storage.Task) {
	b.taskDelegation.RemoveAll()
	for _, link := range []struct {
		caption     string
		project, id *string
	}{
		{"Delegated from ", task.DelegatedFromProjectIdent, task.DelegatedFromTaskID},
		{"Delegated to ", task.DelegatedToProjectIdent, task.DelegatedToTaskID},
	} {
		if link.project == nil || *link.project == "" || link.id == nil || *link.id == "" {
			continue
		}
		project, id := *link.project, *link.id
		button := widget.NewButton(link.caption+project, func() {
			b.openTaskFromProject(project, id)
		})
		button.Alignment = widget.ButtonAlignLeading
		b.taskDelegation.Add(button)
	}
}

// scheduledCaption marks a task a schedule started, with the occurrence that
// started it, so the copies of one schedule can be told apart.
func scheduledCaption(reporter string, createdAt int64) string {
	name, scheduled := strings.CutPrefix(reporter, "schedule:")
	if !scheduled {
		return ""
	}
	return " · Scheduled " + name + " · " + time.UnixMilli(createdAt).Format("Jan 2 3:04 PM")
}

// scheduleLabel describes one schedule: what it starts, when, on which
// machine, and its next occurrence.
func scheduleLabel(schedule storage.TaskSchedule) string {
	label := fmt.Sprintf("Scheduled %s · %s · %s %s", schedule.Name, schedule.Title, schedule.Cron, schedule.Timezone)
	if schedule.Hostname != "" {
		label += " · on " + schedule.Hostname
	}
	return label + " · " + scheduleState(schedule)
}

func scheduleState(schedule storage.TaskSchedule) string {
	if schedule.Enabled && schedule.NextRunAt != nil {
		return "next " + time.UnixMilli(*schedule.NextRunAt).Format("Jan 2 3:04 PM")
	}
	return "paused"
}

// showSchedules lists the project's schedules, one row each. A row opens the
// schedule's editor under it and closes it again.
func (board *taskBoard) showSchedules(schedules []storage.TaskSchedule, machines []storage.TaskMachineCapacity) {
	board.scheduleItems, board.machines = schedules, machines
	board.schedules.RemoveAll()
	for _, schedule := range schedules {
		row := widget.NewButton(scheduleLabel(schedule), func() {
			if board.openSchedule == schedule.Name {
				board.openSchedule = ""
			} else {
				board.openSchedule = schedule.Name
			}
			board.showSchedules(board.scheduleItems, board.machines)
		})
		row.Alignment = widget.ButtonAlignLeading
		board.schedules.Add(row)
		if schedule.Name == board.openSchedule {
			board.scheduleEditor.show(board.project, schedule, machines)
			board.schedules.Add(board.scheduleEditor.content)
		}
	}
	board.scheduleView.SetMinSize(fyne.NewSize(0, min(board.schedules.MinSize().Height, scheduleViewHeight)))
	if len(schedules) == 0 {
		board.scheduleView.Hide()
	} else {
		board.scheduleView.Show()
	}
}

// scheduleViewHeight is the most of the board the schedule rows and open
// editor take; the rest scrolls, leaving the task lanes in view.
const scheduleViewHeight = 280

const scheduleAnyMachine = "Any machine"

// scheduleMachineOptions lists the machines a schedule can name: any machine,
// the project's machines, and the saved machine when it is not connected.
func scheduleMachineOptions(machines []storage.TaskMachineCapacity, saved string) []string {
	names := []string{}
	seen := map[string]bool{}
	add := func(name string) {
		key := strings.ToLower(strings.TrimSpace(name))
		if key != "" && !seen[key] {
			seen[key] = true
			names = append(names, strings.TrimSpace(name))
		}
	}
	add(saved)
	for _, machine := range machines {
		if machine.Hostname != nil {
			add(*machine.Hostname)
		}
	}
	sort.Strings(names)
	return append([]string{scheduleAnyMachine}, names...)
}

// scheduleLabelLine writes one label on one line: a line break inside a label
// is shown as \n and a backslash as \\, so each line is exactly one label.
var scheduleLabelLine = strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\r", `\r`)

// scheduleLabelRead reverses scheduleLabelLine for a line the operator typed.
var scheduleLabelRead = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\r`, "\r")

// scheduleLabelText shows labels one per line, as the editor reads them back.
func scheduleLabelText(labels []string) string {
	lines := make([]string, len(labels))
	for i, label := range labels {
		lines[i] = scheduleLabelLine.Replace(label)
	}
	return strings.Join(lines, "\n")
}

// scheduleLabels reads the label field back, one label per line. A line that
// still shows a saved label is returned exactly as saved, spaces and line
// breaks included, so editing one label never changes another; any other line
// is trimmed and read in the same form, so \\ is a backslash and \n a line
// break in an edited label too.
func scheduleLabels(text string, saved []string) []string {
	kept := map[string]string{}
	for _, label := range saved {
		kept[scheduleLabelLine.Replace(label)] = label
	}
	labels := []string{}
	for _, line := range strings.Split(text, "\n") {
		if label, ok := kept[line]; ok && label != "" {
			labels = append(labels, label)
		} else if line = strings.TrimSpace(line); line != "" {
			labels = append(labels, scheduleLabelRead.Replace(line))
		}
	}
	return labels
}

// scheduleEdit is the change that turns the saved schedule into the edited
// form. Fields left as they were are not sent.
func scheduleEdit(saved storage.TaskSchedule, cron, timezone, machine, title, labels, specification string) storage.TaskScheduleUpdate {
	var update storage.TaskScheduleUpdate
	changed := func(value, current string, target **string) {
		if value = strings.TrimSpace(value); value != current {
			*target = &value
		}
	}
	if strings.EqualFold(strings.TrimSpace(machine), scheduleAnyMachine) {
		machine = ""
	}
	changed(cron, saved.Cron, &update.Cron)
	changed(timezone, saved.Timezone, &update.Timezone)
	changed(machine, saved.Hostname, &update.Hostname)
	changed(title, saved.Title, &update.Title)
	changed(specification, saved.Specification, &update.Specification)
	// An untouched label field sends no labels, so saving another field never
	// rewrites them.
	if labels != scheduleLabelText(saved.Labels) {
		edited := scheduleLabels(labels, saved.Labels)
		if !slices.Equal(edited, saved.Labels) {
			update.Labels = &edited
		}
	}
	return update
}

// scheduleEditor shows one schedule's definition in editable form.
type scheduleEditor struct {
	browser *Browser
	content *fyne.Container
	project string
	saved   storage.TaskSchedule
	choices []storage.TaskMachineCapacity
	heading *canvas.Text
	state   *widget.Label
	message *widget.Label
	machine *widget.SelectEntry
	// Entries in the order scheduleEdit takes them after the machine.
	cron, timezone, title, labels, specification *widget.Entry
	save, toggle                                 *widget.Button
}

func newScheduleEditor(b *Browser) *scheduleEditor {
	e := &scheduleEditor{browser: b, heading: browserSectionHeading("SCHEDULE"), state: widget.NewLabel(""), message: widget.NewLabel(""),
		machine: widget.NewSelectEntry(nil), cron: widget.NewEntry(), timezone: widget.NewEntry(), title: widget.NewEntry(),
		labels: widget.NewMultiLineEntry(), specification: widget.NewMultiLineEntry()}
	e.machine.SetPlaceHolder(scheduleAnyMachine)
	e.labels.SetPlaceHolder("One label per line, such as os:linux")
	e.labels.SetMinRowsVisible(2)
	e.specification.Wrapping = fyne.TextWrapWord
	e.specification.SetMinRowsVisible(6)
	e.message.Wrapping = fyne.TextWrapWord
	e.message.Hide()
	e.save = widget.NewButton("Save schedule", e.submit)
	e.save.Importance = widget.HighImportance
	e.toggle = widget.NewButton("Pause", func() {
		enabled := !e.saved.Enabled
		e.write(storage.TaskScheduleUpdate{Enabled: &enabled}, func() string {
			done := "Paused."
			if enabled {
				done = "Resumed."
			}
			if e.draft() != (storage.TaskScheduleUpdate{}) {
				done += " The changes typed here are not saved yet: choose Save schedule to apply them."
			}
			return done
		})
	})
	form := widget.NewForm(
		widget.NewFormItem("Cron", e.cron), widget.NewFormItem("Timezone", e.timezone), widget.NewFormItem("Machine", e.machine),
		widget.NewFormItem("Title", e.title), widget.NewFormItem("Labels", e.labels), widget.NewFormItem("Task sent to the agent", e.specification))
	e.content = container.NewVBox(e.heading, e.state, form, container.NewHBox(e.save, e.toggle), e.message)
	return e
}

// show presents a schedule. Typed edits survive a refresh of the same saved
// definition, and so pausing or resuming it; only its state and the machine
// choices follow the refresh.
func (e *scheduleEditor) show(project string, schedule storage.TaskSchedule, machines []storage.TaskMachineCapacity) {
	reload := e.project != project || e.saved.Name != schedule.Name || e.saved.Cron != schedule.Cron || e.saved.Timezone != schedule.Timezone ||
		e.saved.Hostname != schedule.Hostname || e.saved.Title != schedule.Title || e.saved.Specification != schedule.Specification ||
		!slices.Equal(e.saved.Labels, schedule.Labels)
	e.project, e.saved, e.choices = project, schedule, machines
	e.heading.Text = "SCHEDULE " + schedule.Name
	e.heading.Refresh()
	e.state.SetText(strings.ToUpper(scheduleState(schedule)[:1]) + scheduleState(schedule)[1:])
	e.toggle.SetText("Pause")
	if !schedule.Enabled {
		e.toggle.SetText("Resume")
	}
	e.machine.SetOptions(scheduleMachineOptions(machines, schedule.Hostname))
	if !reload {
		return
	}
	e.cron.SetText(schedule.Cron)
	e.timezone.SetText(schedule.Timezone)
	e.machine.SetText(schedule.Hostname)
	e.title.SetText(schedule.Title)
	e.labels.SetText(scheduleLabelText(schedule.Labels))
	e.specification.SetText(schedule.Specification)
	e.message.Hide()
}

// draft is the change the form holds over the saved schedule.
func (e *scheduleEditor) draft() storage.TaskScheduleUpdate {
	return scheduleEdit(e.saved, e.cron.Text, e.timezone.Text, e.machine.Text, e.title.Text, e.labels.Text, e.specification.Text)
}

func (e *scheduleEditor) submit() {
	update := e.draft()
	if update == (storage.TaskScheduleUpdate{}) {
		e.report("Nothing to save.")
		return
	}
	e.write(update, func() string { return "Saved. It applies from the next started task." })
}

func (e *scheduleEditor) report(text string) {
	e.message.SetText(text)
	e.message.Show()
}

// write sends one change and shows the schedule the gateway saved, then
// reports done. The form is locked until the answer arrives, so nothing typed
// meanwhile can be lost to it.
func (e *scheduleEditor) write(update storage.TaskScheduleUpdate, done func() string) {
	b, project, name := e.browser, e.project, e.saved.Name
	form := []fyne.Disableable{e.cron, e.timezone, e.machine, e.title, e.labels, e.specification, e.save, e.toggle}
	for _, field := range form {
		field.Disable()
	}
	finish := func(saved *storage.TaskSchedule, err error) {
		for _, field := range form {
			field.Enable()
		}
		// The answer belongs in the form only while it still shows that schedule.
		showing := e.project == project && e.saved.Name == name
		if err != nil {
			if showing {
				e.report("Schedule not saved: " + err.Error())
			}
			return
		}
		if showing {
			e.show(project, *saved, e.choices)
			e.report(done())
		}
		// A board read that began before this write would show the schedule as it was.
		b.taskBoard.readGeneration++
		b.taskBoard.loading = false
		b.taskBoard.refresh()
		// So would a read of the open task, which shows the same schedule.
		b.mu.Lock()
		open := b.selectedTask
		b.mu.Unlock()
		b.refreshTaskAfterMutation(project, open)
	}
	if !b.launch(func(ctx context.Context) {
		saved, err := b.client.UpdateTaskSchedule(ctx, project, name, update)
		b.dispatch(func() { finish(saved, err) })
	}) {
		finish(nil, fmt.Errorf("browser is closed"))
	}
}

// collapseScheduledRuns keeps one task for each schedule: its newest run, and
// any earlier run that is still open. The other runs are listed under the task
// a schedule started, so a schedule does not fill the list with copies.
func collapseScheduledRuns(items []storage.TaskSummary) []storage.TaskSummary {
	newest := map[string]storage.TaskSummary{}
	for _, task := range items {
		if !strings.HasPrefix(task.Reporter, "schedule:") {
			continue
		}
		if current, seen := newest[task.Reporter]; !seen || task.CreatedAt > current.CreatedAt {
			newest[task.Reporter] = task
		}
	}
	kept := make([]storage.TaskSummary, 0, len(items))
	for _, task := range items {
		finished := task.Status == browserStatusDone || task.Status == "cancelled"
		if latest, scheduled := newest[task.Reporter]; scheduled && finished && latest.ID != task.ID {
			continue
		}
		kept = append(kept, task)
	}
	return kept
}

// scheduleRunLabel describes one occurrence of a schedule.
func scheduleRunLabel(run storage.TaskScheduleRun) string {
	label := time.UnixMilli(run.ScheduledFor).Format("Jan 2 3:04 PM") + " · " + strings.ReplaceAll(run.Outcome, "_", " ")
	if run.TaskStatus != nil {
		label += " · " + browserStatusLabel(*run.TaskStatus)
	}
	if run.Detail != nil && *run.Detail != "" {
		label += " · " + *run.Detail
	}
	return label
}

// showSchedule shows, under the open task, the editable definition of the
// schedule that started it and its recent runs, newest first. A run that
// started a task opens it.
func (b *Browser) showSchedule(project, open string, schedule *storage.TaskSchedule, machines []storage.TaskMachineCapacity, runs []storage.TaskScheduleRun) {
	if schedule != nil {
		b.taskSchedule.show(project, *schedule, machines)
		b.taskSubtasks.Add(b.taskSchedule.content)
	}
	if len(runs) == 0 {
		return
	}
	b.taskSubtasks.Add(browserSectionHeading("SCHEDULE RUNS"))
	for _, run := range runs {
		button := widget.NewButton(scheduleRunLabel(run), func() {
			b.openTaskFromProject(project, *run.TaskID)
		})
		button.Alignment = widget.ButtonAlignLeading
		if run.TaskID == nil || *run.TaskID == open {
			button.Disable()
		}
		b.taskSubtasks.Add(button)
	}
}
