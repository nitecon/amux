package hud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

const issueNoMachine = "No machine is running agents for this project"

func issueFixture(now time.Time) storage.ProjectIssues {
	return storage.ProjectIssues{ProjectIdent: "target", Tasks: []storage.TaskIssue{
		{TaskID: "t1", Title: "Build dependency", SourceProjectIdent: "sre", SourceTaskID: "s1", CreatedAt: now.Add(-20 * time.Hour).UnixMilli(), Reason: issueNoMachine},
	}}
}

func TestIssuesButtonLabelShowsProjectCount(t *testing.T) {
	tests := []struct {
		name  string
		count int
		want  string
	}{
		{name: "no projects", count: 0, want: "Issues"},
		{name: "one project", count: 1, want: "Issues · 1"},
		{name: "several projects", count: 4, want: "Issues · 4"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := issuesButtonLabel(tt.count); got != tt.want {
				t.Errorf("issuesButtonLabel(%d)\n Recv: %#v\n Want %#v", tt.count, got, tt.want)
			}
		})
	}
}

func TestIssueAgeUsesTheLargestWholeUnit(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	tests := []struct {
		name string
		ago  time.Duration
		want string
	}{
		{name: "seconds", ago: 30 * time.Second, want: "<1m"},
		{name: "minutes", ago: 5 * time.Minute, want: "5m"},
		{name: "hours", ago: 20 * time.Hour, want: "20h"},
		{name: "days", ago: 55 * time.Hour, want: "2d"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := issueAge(now.Add(-tt.ago).UnixMilli(), now); got != tt.want {
				t.Errorf("issueAge(%v)\n Recv: %#v\n Want %#v", tt.ago, got, tt.want)
			}
		})
	}
}

func TestIssueRowSummarisesAProject(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	seen, host := now.Add(-55*time.Hour).UnixMilli(), "defcon3-2.local"
	one := issueFixture(now)
	two := issueFixture(now)
	two.Tasks = append(two.Tasks, storage.TaskIssue{TaskID: "t2", Title: "Second", SourceProjectIdent: "amux", CreatedAt: now.Add(-time.Hour).UnixMilli(), Reason: "No online machine meets this task's platform requirement"})
	two.LastRunnerSeenAt, two.LastRunnerHostname = &seen, &host
	same := issueFixture(now)
	same.Tasks = append(same.Tasks, same.Tasks[0])
	same.LastRunnerSeenAt = &seen
	tests := []struct {
		name    string
		project storage.ProjectIssues
		want    []string
	}{
		{name: "one task and no runner ever", project: one, want: []string{"target", "1", "sre", "20h", issueNoMachine, "never"}},
		{name: "two sources with different reasons", project: two, want: []string{"target", "2", "sre, amux", "20h", "several", "defcon3-2.local · 2d ago"}},
		{name: "one source repeated and an unnamed runner", project: same, want: []string{"target", "2", "sre", "20h", issueNoMachine, "2d ago"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := issueRow(tt.project, now); !reflect.DeepEqual(got, tt.want) || len(got) != len(issueColumns) {
				t.Errorf("issueRow()\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}

func TestIssuesButtonIsOrangeOnEveryMainViewWhileProjectsAreListed(t *testing.T) {
	for _, variant := range []fyne.ThemeVariant{theme.VariantDark, theme.VariantLight} {
		r, g, b, _ := toolbarTheme{Theme: WorkspaceTheme()}.Color(theme.ColorNameWarning, variant).RGBA()
		if r>>8 < 200 || g>>8 < 100 || g>>8 > 200 || b>>8 > 100 {
			t.Fatalf("warning importance is not orange in variant %d: %d %d %d", variant, r>>8, g>>8, b>>8)
		}
	}
	tests := []struct {
		name     string
		projects int
		mainView string
		label    string
		want     widget.Importance
	}{
		{name: "listed while another view is open", projects: 1, mainView: "Chat", label: "Issues · 1", want: widget.WarningImportance},
		{name: "listed while Issues is open", projects: 2, mainView: "Issues", label: "Issues · 2", want: widget.WarningImportance},
		{name: "empty while another view is open", mainView: "Chat", label: "Issues", want: widget.MediumImportance},
		{name: "empty while Issues is open", mainView: "Issues", label: "Issues", want: widget.HighImportance},
	}
	app := fynetest.NewApp()
	defer app.Quit()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			button := widget.NewButton("Issues", nil)
			b := &Browser{mainView: tt.mainView, mainViewButtons: map[string]*widget.Button{"Issues": button}, issues: &issuesView{items: make([]storage.ProjectIssues, tt.projects)}}
			b.applyIssuesButton()
			if button.Text != tt.label || button.Importance != tt.want {
				t.Errorf("applyIssuesButton()\n Recv: %#v, %#v\n Want %#v, %#v", button.Text, button.Importance, tt.label, tt.want)
			}
		})
	}
}

func TestIssuesRefreshShowsGatewayStateAndClearsIt(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		label  string
		text   string
		want   widget.Importance
	}{
		{name: "a project is listed", status: 200, body: `[{"project_ident":"target","tasks":[{"task_id":"t1","title":"Build dependency","source_project_ident":"sre","reason":"` + issueNoMachine + `"}]}]`,
			label: "Issues · 1", text: "1 project has delegated tasks", want: widget.WarningImportance},
		{name: "the row is gone", status: 200, body: `[]`, label: "Issues", text: "No delegated task is waiting for a runner.", want: widget.MediumImportance},
		{name: "gateway without the route", status: 404, body: `404 page not found`, label: "Issues", text: "Issues unavailable: ", want: widget.MediumImportance},
	}
	app := fynetest.NewApp()
	defer app.Quit()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			client, err := gatewayclient.New(server.URL, "test-key", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			callbacks := newUICallbacks()
			button := widget.NewButton("Issues", nil)
			b := &Browser{ctx: context.Background(), client: client, dispatch: callbacks.dispatch, mainView: "Chat", mainViewButtons: map[string]*widget.Button{"Issues": button}}
			b.issues = b.newIssuesView()
			// A row listed by an earlier refresh must not outlive this one.
			b.issues.items = []storage.ProjectIssues{issueFixture(time.Now()), issueFixture(time.Now())}
			b.refreshIssues()
			b.wg.Wait()
			callbacks.pump()
			if button.Text != tt.label || button.Importance != tt.want || !strings.HasPrefix(b.issues.status.Text, tt.text) || b.issues.loading {
				t.Errorf("refreshIssues()\n Recv: %#v, %#v, %#v\n Want %#v, %#v, %#v", button.Text, button.Importance, b.issues.status.Text, tt.label, tt.want, tt.text)
			}
		})
	}
}

func TestIssuesPageListsAProjectsTasksAndOpensOneInItsProject(t *testing.T) {
	tests := []struct {
		name     string
		selected bool
		want     int
	}{
		{name: "no project selected", want: 0},
		{name: "selected project lists its task", selected: true, want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newLocalBrowser(t)
			if b.mainViews["Issues"] != b.issues.content || b.mainViewButtons["Issues"] == nil {
				t.Fatal("Issues is not a main view with a toolbar button")
			}
			b.issues.items = []storage.ProjectIssues{issueFixture(time.Now())}
			b.setMainView("Issues")
			if rows, columns := b.issues.table.Length(); rows != 1 || columns != 6 {
				t.Fatalf("table is %d x %d, want 1 x 6", rows, columns)
			}
			if tt.selected {
				b.issues.table.Select(widget.TableCellID{Row: 0, Col: 0})
			}
			if got := len(b.issues.tasks.Objects); got != tt.want {
				t.Fatalf("blocked task rows\n Recv: %#v\n Want %#v", got, tt.want)
			}
			if !tt.selected {
				return
			}
			task := b.issues.tasks.Objects[1].(*widget.Button)
			if !strings.HasPrefix(task.Text, "Build dependency · from sre · 20h · "+issueNoMachine) {
				t.Errorf("task row %q", task.Text)
			}
			fynetest.Tap(task)
			if b.selectedProject != "target" || b.selectedTask != "t1" || b.mainView != "Tasks" {
				t.Errorf("opened task\n Recv: %#v, %#v, %#v\n Want \"target\", \"t1\", \"Tasks\"", b.selectedProject, b.selectedTask, b.mainView)
			}
			if b.mainViewButtons["Issues"].Importance != widget.WarningImportance {
				t.Errorf("Issues button lost its highlight on the Tasks view")
			}
		})
	}
}

func TestIssuesRefreshKeepsTheSelectionOnItsProject(t *testing.T) {
	named := func(idents ...string) []storage.ProjectIssues {
		var items []storage.ProjectIssues
		for _, ident := range idents {
			item := issueFixture(time.Now())
			item.ProjectIdent = ident
			items = append(items, item)
		}
		return items
	}
	tests := []struct {
		name         string
		after        []string
		wantSelected string
		wantRows     int
		// reselect is the project shown after selecting the first row again.
		reselect string
	}{
		{name: "selected project cleared while another remains", after: []string{"b"}, wantSelected: "", wantRows: 0, reselect: "b"},
		{name: "selected project moved to another row", after: []string{"c", "a"}, wantSelected: "a", wantRows: 2, reselect: "c"},
		{name: "nothing left", after: nil, wantSelected: "", wantRows: 0, reselect: ""},
	}
	app := fynetest.NewApp()
	defer app.Quit()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := &Browser{}
			b.issues = b.newIssuesView()
			b.issues.items = named("a", "b")
			b.renderIssues()
			b.issues.table.Select(widget.TableCellID{Row: 0, Col: 0})
			b.issues.items = named(tt.after...)
			b.renderIssues()
			if got := b.issues.selected; got != tt.wantSelected || len(b.issues.tasks.Objects) != tt.wantRows {
				t.Errorf("after refresh\n Recv: %#v with %d task rows\n Want %#v with %d", got, len(b.issues.tasks.Objects), tt.wantSelected, tt.wantRows)
			}
			b.issues.table.Select(widget.TableCellID{Row: 0, Col: 0})
			if got := b.issues.selected; got != tt.reselect {
				t.Errorf("selecting the first row\n Recv: %#v\n Want %#v", got, tt.reselect)
			}
		})
	}
}

func TestIssuesTaskListScrollsInsteadOfGrowingThePage(t *testing.T) {
	tests := []struct {
		name  string
		tasks int
	}{
		{name: "one blocked task", tasks: 1},
		{name: "more blocked tasks than fit a window", tasks: 300},
	}
	app := fynetest.NewApp()
	defer app.Quit()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := &Browser{}
			b.issues = b.newIssuesView()
			empty := b.issues.content.MinSize().Height
			project := issueFixture(time.Now())
			for len(project.Tasks) < tt.tasks {
				project.Tasks = append(project.Tasks, project.Tasks[0])
			}
			b.issues.items = []storage.ProjectIssues{project}
			b.renderIssues()
			b.issues.table.Select(widget.TableCellID{Row: 0, Col: 0})
			if rows := len(b.issues.tasks.Objects); rows != tt.tasks+1 {
				t.Fatalf("task rows\n Recv: %#v\n Want %#v", rows, tt.tasks+1)
			}
			if got := b.issues.content.MinSize().Height; got != empty {
				t.Errorf("page minimum height\n Recv: %#v\n Want %#v", got, empty)
			}
		})
	}
}

func TestIssuesRefreshKeepsTheSelectedCellUnlessItsProjectMoves(t *testing.T) {
	named := func(idents ...string) []storage.ProjectIssues {
		var items []storage.ProjectIssues
		for _, ident := range idents {
			item := issueFixture(time.Now())
			item.ProjectIdent = ident
			items = append(items, item)
		}
		return items
	}
	tests := []struct {
		name string
		// after is the list the refresh brings; the user selected project a's last column.
		after       []string
		wantSelects int
		wantCell    *widget.TableCellID
	}{
		{name: "project stays on its row", after: []string{"a", "b"}, wantSelects: 0, wantCell: &widget.TableCellID{Row: 0, Col: 5}},
		{name: "project moves to another row", after: []string{"c", "a"}, wantSelects: 1, wantCell: &widget.TableCellID{Row: 1, Col: 5}},
		{name: "project is no longer listed", after: []string{"b"}, wantSelects: 0},
	}
	app := fynetest.NewApp()
	defer app.Quit()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := &Browser{}
			b.issues = b.newIssuesView()
			b.issues.items = named("a", "b")
			b.renderIssues()
			b.issues.table.Select(widget.TableCellID{Row: 0, Col: 5})
			selects, onSelected := 0, b.issues.table.OnSelected
			b.issues.table.OnSelected = func(id widget.TableCellID) { selects++; onSelected(id) }
			b.issues.items = named(tt.after...)
			b.renderIssues()
			if selects != tt.wantSelects || !reflect.DeepEqual(b.issues.cell, tt.wantCell) {
				t.Errorf("renderIssues()\n Recv: %d selections, cell %#v\n Want %d selections, cell %#v", selects, b.issues.cell, tt.wantSelects, tt.wantCell)
			}
		})
	}
}
