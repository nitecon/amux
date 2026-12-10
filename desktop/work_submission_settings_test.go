package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/worksubmission"
)

func TestWorkSubmissionSettingsDraftSavesOnlyOnSaveAndCancelRestoresLastSaved(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	path := filepath.Join(t.TempDir(), "nested", "work-preferences.json")
	p := newWorkSubmissionSettingsPanel(path, nil)
	window := fynetest.NewWindow(p.accordion)
	defer window.Close()
	window.Show()
	p.accordion.Open(0)
	if p.draft != worksubmission.DefaultPreferences() {
		t.Fatalf("initial draft = %+v", p.draft)
	}
	p.mode.SetSelected("Pull request")
	p.prefix.SetText("review/")
	want := worksubmission.Preferences{Mode: worksubmission.PullRequestMode, BranchPrefix: "review/"}
	if p.draft != want {
		t.Fatalf("draft edits = %+v, want %+v", p.draft, want)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("editing draft wrote settings before Save: %v", err)
	}
	p.save.OnTapped()
	if got, err := worksubmission.LoadPreferences(path); err != nil || got != want {
		t.Fatalf("saved settings = %+v, %v", got, err)
	}
	p.prefix.SetText("discarded/")
	p.cancel.OnTapped()
	if p.draft != want || p.prefix.Text != want.BranchPrefix || !strings.Contains(p.status.Text, "discarded") {
		t.Fatalf("Cancel did not restore the last saved draft: %+v status=%q", p.draft, p.status.Text)
	}
	if got, err := worksubmission.LoadPreferences(path); err != nil || got != want {
		t.Fatalf("Cancel changed saved preferences: %+v, %v", got, err)
	}
}

func TestWorkSubmissionSettingsSaveErrorKeepsDraftAndCancelKeepsLoadErrorVisible(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	const invalid = `{"work_submission":{"mode":null}}`
	if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
		t.Fatal(err)
	}
	p := newWorkSubmissionSettingsPanel(path, nil)
	window := fynetest.NewWindow(p.accordion)
	defer window.Close()
	window.Show()
	p.accordion.Open(0)
	p.mode.SetSelected("Pull request")
	p.prefix.SetText("review/")
	wantDraft := worksubmission.Preferences{Mode: worksubmission.PullRequestMode, BranchPrefix: "review/"}
	p.save.OnTapped()
	if p.draft != wantDraft || !strings.Contains(p.status.Text, "Could not save work submission preferences") {
		t.Fatalf("failed Save lost draft or error: %+v status=%q", p.draft, p.status.Text)
	}
	p.cancel.OnTapped()
	if p.draft != worksubmission.DefaultPreferences() || !strings.Contains(p.status.Text, "Could not load work submission preferences") {
		t.Fatalf("Cancel did not restore defaults and retain load error: %+v status=%q", p.draft, p.status.Text)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != invalid {
		t.Fatalf("failed settings save overwrote invalid file: %q, %v", data, err)
	}
}

func TestWorkSubmissionSettingsWrappedStatusFitsTaskColumn(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	p := newWorkSubmissionSettingsPanel(filepath.Join(t.TempDir(), "prefs.json"), nil)
	root := container.NewHSplit(p.accordion, widget.NewLabel("Details"))
	p.setRoot(root)
	window := fynetest.NewWindow(root)
	defer window.Close()
	window.Resize(fyne.NewSize(1120, 760))
	window.Show()
	p.accordion.Open(0)
	p.setStatus("Could not save work submission preferences: " + strings.Repeat("synthetic path and permission error ", 8))
	_ = window.Canvas().Capture()
	if p.status.Size().Height+1 < p.status.MinSize().Height {
		t.Fatalf("wrapped status size %v at %v is smaller than its minimum %v; accordion=%v open=%v root=%v prefix=%v mode=%v", p.status.Size(), p.status.Position(), p.status.MinSize(), p.accordion.Size(), p.accordion.Items[0].Open, root.Size(), p.prefix.Size(), p.mode.Size())
	}
	if p.status.Size().Width > p.accordion.Size().Width+1 {
		t.Fatalf("status width %v exceeds task column %v", p.status.Size().Width, p.accordion.Size().Width)
	}
}

func TestWorkSubmissionSettingsIgnoresDirectSaveAfterClose(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	path := filepath.Join(t.TempDir(), "prefs.json")
	p := newWorkSubmissionSettingsPanel(path, nil)
	p.draft.Mode = worksubmission.PullRequestMode
	p.close()
	p.saveDraft()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("closed panel persisted settings: %v", err)
	}
}

func TestWorkSubmissionSettingsStaleDraftKeepsFieldChangedElsewhere(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	p := newWorkSubmissionSettingsPanel(path, nil)
	window := fynetest.NewWindow(p.accordion)
	defer window.Close()
	window.Show()
	p.accordion.Open(0)
	p.prefix.SetText("desk/")
	// Another writer (the CLI) changes the mode after the panel loaded.
	if err := worksubmission.SavePreferences(path, worksubmission.Preferences{Mode: worksubmission.PullRequestMode, BranchPrefix: "amux/"}); err != nil {
		t.Fatal(err)
	}
	p.save.OnTapped()
	want := worksubmission.Preferences{Mode: worksubmission.PullRequestMode, BranchPrefix: "desk/"}
	if got, err := worksubmission.LoadPreferences(path); err != nil || got != want {
		t.Fatalf("stale draft overwrote the other writer's mode: %+v, %v", got, err)
	}
	if p.draft != want || p.confirmed != want || p.mode.Selected != "Pull request" {
		t.Fatalf("panel did not adopt the saved value: draft=%+v confirmed=%+v mode=%q", p.draft, p.confirmed, p.mode.Selected)
	}
}

func TestWorkSubmissionSettingsListsEditsAndRemovesAlwaysAllowRules(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	project := filepath.Join(t.TempDir(), "project")
	if err := worksubmission.AddToolApproval(path, "bash *"); err != nil {
		t.Fatal(err)
	}
	if err := worksubmission.AddDirectoryToolApproval(path, project, "git log *"); err != nil {
		t.Fatal(err)
	}
	p := newWorkSubmissionSettingsPanel(path, nil)
	window := fynetest.NewWindow(p.accordion)
	defer window.Close()
	window.Show()
	p.accordion.Open(0)
	// Each scope is a heading followed by one row per rule.
	row := func(index int) (*widget.Entry, *widget.Button, *widget.Button) {
		t.Helper()
		border := p.rules.Objects[index].(*fyne.Container)
		var entry *widget.Entry
		var buttons []*widget.Button
		for _, object := range border.Objects {
			switch value := object.(type) {
			case *widget.Entry:
				entry = value
			case *fyne.Container:
				for _, button := range value.Objects {
					buttons = append(buttons, button.(*widget.Button))
				}
			}
		}
		return entry, buttons[0], buttons[1]
	}
	if got := len(p.rules.Objects); got != 4 || p.rules.Objects[0].(*widget.Label).Text != "All directories" || p.rules.Objects[2].(*widget.Label).Text != project {
		t.Fatalf("rule list has %d objects, want two headed scopes", got)
	}
	entry, update, _ := row(1)
	if entry.Text != "bash *" || !update.Disabled() {
		t.Fatalf("global row = %q, update disabled = %v", entry.Text, update.Disabled())
	}
	entry.SetText("  ")
	update.OnTapped()
	if rules, _ := worksubmission.LoadToolApprovals(path); len(rules) != 1 || !strings.Contains(p.status.Text, "use Remove") {
		t.Fatalf("blank edit changed rules %v, status=%q", rules, p.status.Text)
	}
	entry.SetText("bash -n *")
	update.OnTapped()
	if rules, _ := worksubmission.LoadToolApprovals(path); len(rules) != 1 || rules[0] != "bash -n *" || !strings.Contains(p.status.Text, "updated") {
		t.Fatalf("edited global rules = %v, status=%q", rules, p.status.Text)
	}
	_, _, remove := row(3)
	remove.OnTapped()
	saved, err := worksubmission.SavedToolApprovals(path)
	if err != nil || len(saved) != 1 || saved[0].Directory != "" || len(p.rules.Objects) != 2 || !strings.Contains(p.status.Text, "removed") {
		t.Fatalf("after removing the directory rule: saved=%+v err=%v rows=%d status=%q", saved, err, len(p.rules.Objects), p.status.Text)
	}
	// A rule saved elsewhere appears after Reload rules.
	if err := worksubmission.AddToolApproval(path, "git status"); err != nil {
		t.Fatal(err)
	}
	p.reload.OnTapped()
	if len(p.rules.Objects) != 3 {
		t.Fatalf("reload shows %d objects, want heading and two rules", len(p.rules.Objects))
	}
	_, _, remove = row(1)
	p.close()
	remove.OnTapped()
	if rules, _ := worksubmission.LoadToolApprovals(path); len(rules) != 2 {
		t.Fatalf("closed panel removed a rule: %v", rules)
	}
}

func TestWorkSubmissionSettingsKeepsRuleDraftWhenAnotherRuleChanges(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	for _, rule := range []string{"bash *", "git status", "go test *"} {
		if err := worksubmission.AddToolApproval(path, rule); err != nil {
			t.Fatal(err)
		}
	}
	p := newWorkSubmissionSettingsPanel(path, nil)
	window := fynetest.NewWindow(p.accordion)
	defer window.Close()
	window.Show()
	p.accordion.Open(0)
	// Rows follow the "All directories" heading at index 0.
	row := func(index int) (*widget.Entry, []*widget.Button) {
		t.Helper()
		var entry *widget.Entry
		var buttons []*widget.Button
		for _, object := range p.rules.Objects[index].(*fyne.Container).Objects {
			switch value := object.(type) {
			case *widget.Entry:
				entry = value
			case *fyne.Container:
				for _, button := range value.Objects {
					buttons = append(buttons, button.(*widget.Button))
				}
			}
		}
		return entry, buttons
	}
	first, _ := row(1)
	first.SetText("bash -n *")
	_, buttons := row(3)
	buttons[1].OnTapped() // Remove "go test *"
	first, buttons = row(1)
	if first.Text != "bash -n *" || buttons[0].Disabled() {
		t.Fatalf("removing another rule discarded the draft: %q, update disabled = %v", first.Text, buttons[0].Disabled())
	}
	second, buttons := row(2)
	second.SetText("git status -s")
	buttons[0].OnTapped() // Update "git status"
	first, buttons = row(1)
	if first.Text != "bash -n *" || buttons[0].Disabled() {
		t.Fatalf("updating another rule discarded the draft: %q", first.Text)
	}
	if second, buttons := row(2); second.Text != "git status -s" || !buttons[0].Disabled() {
		t.Fatalf("saved row kept a stale draft: %q", second.Text)
	}
	buttons[0].OnTapped() // Update the drafted first rule
	if rules, _ := worksubmission.LoadToolApprovals(path); len(rules) != 2 || rules[0] != "bash -n *" || rules[1] != "git status -s" || len(p.ruleDrafts) != 0 {
		t.Fatalf("rules = %v, drafts = %v", rules, p.ruleDrafts)
	}
}
