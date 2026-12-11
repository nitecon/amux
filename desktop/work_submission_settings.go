package desktop

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/worksubmission"
)

type workSubmissionSettingsPanel struct {
	browser   *Browser
	path      string
	accordion *widget.Accordion
	content   *fyne.Container
	root      *container.Split
	mode      *widget.RadioGroup
	prefix    *widget.Entry
	status    *widget.Label
	save      *widget.Button
	cancel    *widget.Button
	rules     *fyne.Container
	reload    *widget.Button
	// ruleDrafts holds unsaved pattern edits by {directory, rule}, so that
	// rebuilding the list after another row changes does not discard them.
	ruleDrafts map[[2]string]string

	confirmed worksubmission.Preferences
	draft     worksubmission.Preferences
	loadErr   error
	closed    bool
}

func newWorkSubmissionSettingsPanel(path string, browser *Browser) *workSubmissionSettingsPanel {
	p := &workSubmissionSettingsPanel{browser: browser, path: path, confirmed: worksubmission.DefaultPreferences()}
	loaded, err := worksubmission.LoadPreferences(path)
	if err == nil {
		p.confirmed = loaded
	}
	p.draft = p.confirmed
	p.loadErr = err
	p.mode = widget.NewRadioGroup([]string{"Commit and push", "Pull request"}, p.selectMode)
	p.mode.Horizontal = true
	p.prefix = widget.NewEntry()
	p.prefix.SetPlaceHolder("amux/")
	p.prefix.OnChanged = func(value string) {
		if p.isClosed() {
			return
		}
		p.draft.BranchPrefix = value
		p.updateButtons()
	}
	p.status = widget.NewLabel("")
	p.status.Wrapping = fyne.TextWrapWord
	intro := widget.NewLabel("Choose how completed task work is submitted. Saving does not start a worker or publish work.")
	intro.Wrapping = fyne.TextWrapWord
	p.save = widget.NewButton("Save", p.saveDraft)
	p.cancel = widget.NewButton("Cancel", p.cancelDraft)
	p.syncWidgets()
	if err != nil {
		p.setStatus("Could not load work submission preferences: " + err.Error())
	} else {
		p.setStatus("Work submission preferences loaded.")
	}
	p.rules = container.NewVBox()
	p.reload = widget.NewButton("Reload rules", func() {
		if p.reloadRules() {
			p.setStatus("Always-allow rules reloaded.")
		}
	})
	rulesIntro := widget.NewLabel("Saved Always-allow rules approve matching tool requests without asking. Update and Remove apply immediately.")
	rulesIntro.Wrapping = fyne.TextWrapWord
	p.content = container.NewVBox(
		intro,
		widget.NewForm(widget.NewFormItem("Submission mode", p.mode), widget.NewFormItem("Pull request branch prefix", p.prefix)),
		container.NewHBox(p.save, p.cancel),
		widget.NewSeparator(),
		rulesIntro,
		p.rules,
		container.NewHBox(p.reload),
		p.status,
	)
	p.reloadRules()
	p.accordion = widget.NewAccordion(widget.NewAccordionItem("Work submission settings", p.content))
	p.updateButtons()
	return p
}

func (p *workSubmissionSettingsPanel) selectMode(value string) {
	if p.isClosed() {
		return
	}
	switch value {
	case "Commit and push":
		p.draft.Mode = worksubmission.CommitAndPush
	case "Pull request":
		p.draft.Mode = worksubmission.PullRequestMode
	default:
		return
	}
	p.updateButtons()
}

func (p *workSubmissionSettingsPanel) saveDraft() {
	if p.isClosed() {
		return
	}
	// Send only the fields edited in this panel so a stale draft cannot
	// overwrite a field another writer changed since the panel loaded.
	var change worksubmission.PreferencesChange
	if p.draft.Mode != p.confirmed.Mode {
		change.Mode = &p.draft.Mode
	}
	if p.draft.BranchPrefix != p.confirmed.BranchPrefix {
		change.BranchPrefix = &p.draft.BranchPrefix
	}
	saved, err := worksubmission.UpdatePreferences(p.path, change)
	if err != nil {
		p.setStatus("Could not save work submission preferences: " + err.Error())
		p.updateButtons()
		return
	}
	p.confirmed = saved
	p.draft = saved
	p.syncWidgets()
	p.loadErr = nil
	p.setStatus("Work submission preferences saved.")
	p.updateButtons()
}

func (p *workSubmissionSettingsPanel) cancelDraft() {
	if p.isClosed() {
		return
	}
	p.draft = p.confirmed
	p.syncWidgets()
	if p.loadErr != nil {
		p.setStatus("Could not load work submission preferences: " + p.loadErr.Error())
	} else {
		p.setStatus("Draft changes discarded.")
	}
	p.updateButtons()
}

func (p *workSubmissionSettingsPanel) syncWidgets() {
	p.mode.SetSelected(workSubmissionModeLabel(p.draft.Mode))
	p.prefix.SetText(p.draft.BranchPrefix)
}

func (p *workSubmissionSettingsPanel) updateButtons() {
	p.save.Enable()
	p.cancel.Enable()
	if p.draft == p.confirmed {
		p.save.Disable()
		p.cancel.Disable()
	}
}

func workSubmissionModeLabel(mode worksubmission.Mode) string {
	switch mode {
	case worksubmission.PullRequestMode:
		return "Pull request"
	default:
		return "Commit and push"
	}
}

func (p *workSubmissionSettingsPanel) close() {
	p.save.Disable()
	p.cancel.Disable()
	p.mode.Disable()
	p.prefix.Disable()
	p.reload.Disable()
	if p.loadErr != nil {
		p.setStatus(fmt.Sprintf("Could not load work submission preferences: %v", p.loadErr))
	}
	p.closed = true
}

func (p *workSubmissionSettingsPanel) isClosed() bool {
	if p.closed || p.browser == nil {
		return p.closed
	}
	p.browser.mu.Lock()
	defer p.browser.mu.Unlock()
	return p.browser.closing
}

func (p *workSubmissionSettingsPanel) setRoot(root *container.Split) {
	p.root = root
}

func (p *workSubmissionSettingsPanel) setStatus(message string) {
	if p.status.Text == message {
		return
	}
	p.status.SetText(message)
	p.refresh()
}

func (p *workSubmissionSettingsPanel) refresh() {
	if p.content != nil {
		p.content.Refresh()
	}
	if p.accordion != nil {
		p.accordion.Refresh()
	}
	if p.root != nil {
		p.root.Refresh()
	}
}

// reloadRules rebuilds the saved Always-allow rule list from the preferences
// file and reports whether it could be read.
func (p *workSubmissionSettingsPanel) reloadRules() bool {
	if p.isClosed() {
		return false
	}
	saved, err := worksubmission.SavedToolApprovals(p.path)
	p.rules.RemoveAll()
	if err != nil {
		p.setStatus("Could not load Always-allow rules: " + err.Error())
		return false
	}
	drafts := p.ruleDrafts
	p.ruleDrafts = map[[2]string]string{}
	if len(saved) == 0 {
		p.rules.Add(widget.NewLabel("No saved rules."))
	}
	for _, scope := range saved {
		title := scope.Directory
		if title == "" {
			title = "All directories"
		}
		heading := widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		heading.Wrapping = fyne.TextWrapBreak
		p.rules.Add(heading)
		for _, rule := range scope.Rules {
			key := [2]string{scope.Directory, rule}
			if draft, edited := drafts[key]; edited {
				p.ruleDrafts[key] = draft
			}
			p.rules.Add(p.ruleRow(scope.Directory, rule))
		}
	}
	p.refresh()
	return true
}

func (p *workSubmissionSettingsPanel) ruleRow(directory, rule string) fyne.CanvasObject {
	entry := widget.NewEntry()
	entry.SetText(rule)
	update := widget.NewButton("Update", func() {
		// An empty edit is refused so that only Remove deletes a rule.
		if strings.TrimSpace(entry.Text) == "" {
			p.setStatus("Could not save Always-allow rule: enter a pattern, or use Remove.")
			return
		}
		p.replaceRule(directory, rule, entry.Text, "updated")
	})
	update.Disable()
	key := [2]string{directory, rule}
	entry.OnChanged = func(value string) {
		if value == rule {
			delete(p.ruleDrafts, key)
			update.Disable()
		} else {
			p.ruleDrafts[key] = value
			update.Enable()
		}
	}
	if draft, edited := p.ruleDrafts[key]; edited {
		entry.SetText(draft)
	}
	remove := widget.NewButton("Remove", func() { p.replaceRule(directory, rule, "", "removed") })
	return container.NewBorder(nil, nil, nil, container.NewHBox(update, remove), entry)
}

// replaceRule saves an edited pattern, or removes the rule when replacement is
// empty.
func (p *workSubmissionSettingsPanel) replaceRule(directory, rule, replacement, done string) {
	if p.isClosed() {
		return
	}
	if err := worksubmission.ReplaceToolApproval(p.path, directory, rule, replacement); err != nil {
		p.setStatus("Could not save Always-allow rule: " + err.Error())
		return
	}
	delete(p.ruleDrafts, [2]string{directory, rule})
	if p.reloadRules() {
		p.setStatus("Always-allow rule " + done + ".")
	}
}
