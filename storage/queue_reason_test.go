package storage

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nitecon/amux/worker/identity/agent"
)

func TestQueueViewReasonSaysWhatAQueuedTaskWaitsOn(t *testing.T) {
	host := "hostA"
	peer := func(project, session, os string) AgentPresence {
		return AgentPresence{PresenceAgent: PresenceAgent{ProjectIdent: project, Hostname: &host, Origin: agent.Origin{SessionID: session, InstanceID: "i", Provider: "codex", OS: os}}}
	}
	full := machinePolicy{settings: []MachineSetting{{Hostname: host, MaxTaskAgents: 1}}, index: map[string]int{"hosta": 0}, running: map[string]int{"hosta": 1}}
	free := machinePolicy{settings: []MachineSetting{}, index: map[string]int{}, running: map[string]int{}}
	auto := json.RawMessage(`{"mode":"auto"}`)
	owner := &agent.Origin{SessionID: "owner", InstanceID: "i", Provider: "codex", OS: "linux"}
	tests := []struct {
		name string
		view queueView
		task Task
		want string
	}{
		{name: "running task has no reason", view: queueView{policy: free}, task: Task{Status: "in_progress", Routing: auto}, want: ""},
		{name: "open question", view: queueView{policy: free}, task: Task{Status: "todo", Routing: auto, WaitingOnUser: true}, want: "Waiting for your answer to its question"},
		{name: "delegated task without its target", view: queueView{policy: free}, task: Task{Status: "todo", Routing: auto, Kind: "delegated", ProjectIdent: "tasks", ID: "missing"}, want: "Waiting on a delegated task that no longer exists"},
		{name: "reserved owner is live", view: queueView{policy: free, peers: []AgentPresence{peer("tasks", "owner", "linux")}}, task: Task{Status: "todo", Routing: auto, ProjectIdent: "tasks", OwnerOrigin: owner}, want: "Offered to its agent on hostA; waiting for it to start"},
		{name: "reserved owner is gone", view: queueView{policy: free}, task: Task{Status: "todo", Routing: auto, ProjectIdent: "tasks", OwnerOrigin: owner}, want: "Reserved for an agent that is not running"},
		{name: "session route nobody took", view: queueView{policy: free}, task: Task{Status: "todo", Routing: json.RawMessage(`{"mode":"session"}`), ProjectIdent: "tasks"}, want: "Routed to one agent session that has not taken it"},
		{name: "no machine for the project", view: queueView{policy: free, peers: []AgentPresence{peer("other", "s", "linux")}}, task: Task{Status: "todo", Routing: auto, ProjectIdent: "tasks"}, want: "No machine is running agents for this project"},
		{name: "platform requirement unmet", view: queueView{policy: free, peers: []AgentPresence{peer("tasks", "s", "linux")}}, task: Task{Status: "todo", Routing: auto, ProjectIdent: "tasks", Labels: []string{"os:windows"}}, want: "No online machine meets this task's platform requirement"},
		{name: "machines at their limit", view: queueView{policy: full, peers: []AgentPresence{peer("tasks", "s", "linux")}}, task: Task{Status: "todo", Routing: auto, ProjectIdent: "tasks"}, want: "All task agent slots are in use on hostA"},
		{name: "capacity available", view: queueView{policy: free, peers: []AgentPresence{peer("tasks", "s", "linux")}}, task: Task{Status: "todo", Routing: auto, ProjectIdent: "tasks"}, want: "Waiting for an idle agent"},
		{name: "named machine is not connected", view: queueView{policy: free, peers: []AgentPresence{peer("tasks", "s", "linux")}}, task: Task{Status: "todo", Routing: json.RawMessage(`{"mode":"auto","hostname":"hostB"}`), ProjectIdent: "tasks"}, want: "Waiting for machine hostB to run agents for this project"},
		{name: "named machine cannot meet the platform requirement", view: queueView{policy: free, peers: []AgentPresence{peer("tasks", "s", "linux")}}, task: Task{Status: "todo", Routing: json.RawMessage(`{"mode":"auto","hostname":"HOSTA"}`), ProjectIdent: "tasks", Labels: []string{"os:windows"}}, want: "Machine HOSTA does not meet this task's platform requirement"},
		{name: "named machine is connected", view: queueView{policy: free, peers: []AgentPresence{peer("tasks", "s", "linux")}}, task: Task{Status: "todo", Routing: json.RawMessage(`{"mode":"auto","hostname":"HOSTA"}`), ProjectIdent: "tasks"}, want: "Waiting for an idle agent"},
		{name: "named machine at its limit", view: queueView{policy: full, peers: []AgentPresence{peer("tasks", "s", "linux")}}, task: Task{Status: "todo", Routing: json.RawMessage(`{"mode":"auto","hostname":"hosta"}`), ProjectIdent: "tasks"}, want: "All task agent slots are in use on hostA"},
	}
	s := taskStore(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.view.reason(context.Background(), s.db, tt.task)
			if err != nil || got != tt.want {
				t.Errorf("reason()\n Recv: %#v, %v\n Want %#v", got, err, tt.want)
			}
		})
	}
}

func TestTasksReportTheQueueReason(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{name: "queued task with no agents online", want: "No machine is running agents for this project"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			task := makeTask(t, s, nil)
			list, err := s.Tasks(ctx, "tasks", []string{"todo"}, false)
			if err != nil || len(list) != 1 || list[0].QueueReason != tt.want {
				t.Errorf("Tasks()\n Recv: %#v, %v\n Want reason %#v", list, err, tt.want)
			}
			detail, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || detail.Task.QueueReason != tt.want {
				t.Errorf("Task()\n Recv: %#v, %v\n Want %#v", detail, err, tt.want)
			}
		})
	}
}

func TestTaskIssuesListsDelegatedTasksNoMachineCanRun(t *testing.T) {
	host := "hostA"
	runner := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "codex", "linux")
	delegate := func(t *testing.T, s *Store, source string, labels ...string) *TaskDelegationResult {
		t.Helper()
		ctx := context.Background()
		parent, err := s.InsertTask(ctx, TaskInsert{Project: source, Title: "Parent", Reporter: "fixture"}, taskActor())
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.DelegateTask(ctx, TaskDelegationInput{SourceProject: source, TargetProject: "target", Title: "Build dependency", Reporter: "fixture", ParentID: &parent.ID, Labels: labels}, taskActor())
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	online := func(t *testing.T, s *Store, at time.Time) {
		t.Helper()
		agent := idleAssignmentAgent("target", runner, at)
		agent.Hostname = &host
		reportAssignmentPresence(t, s, at, "runner", 1, agent)
	}
	const noMachine = "No machine is running agents for this project"
	type row struct {
		project string
		sources []string
		reasons []string
		host    string
	}
	tests := []struct {
		name  string
		setup func(t *testing.T, s *Store)
		want  []row
	}{
		{name: "no machine runs agents for the target", setup: func(t *testing.T, s *Store) { delegate(t, s, "tasks") },
			want: []row{{project: "target", sources: []string{"tasks"}, reasons: []string{noMachine}}}},
		{name: "a machine runs agents for the target", setup: func(t *testing.T, s *Store) { delegate(t, s, "tasks"); online(t, s, time.Now()) }},
		{name: "the last runner is gone", setup: func(t *testing.T, s *Store) { delegate(t, s, "tasks"); online(t, s, time.Now().Add(-time.Hour)) },
			want: []row{{project: "target", sources: []string{"tasks"}, reasons: []string{noMachine}, host: host}}},
		{name: "no online machine meets the platform requirement", setup: func(t *testing.T, s *Store) { delegate(t, s, "tasks", "os:windows"); online(t, s, time.Now()) },
			want: []row{{project: "target", sources: []string{"tasks"}, reasons: []string{"No online machine meets this task's platform requirement"}, host: host}}},
		{name: "a queued task that was not delegated", setup: func(t *testing.T, s *Store) {
			if _, err := s.InsertTask(context.Background(), TaskInsert{Project: "target", Title: "Local", Reporter: "fixture"}, nil); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "two source projects share one row", setup: func(t *testing.T, s *Store) { delegate(t, s, "tasks"); delegate(t, s, "other") },
			want: []row{{project: "target", sources: []string{"tasks", "other"}, reasons: []string{noMachine, noMachine}}}},
		{name: "a cancelled delegated task", setup: func(t *testing.T, s *Store) {
			result := delegate(t, s, "tasks")
			if _, err := s.db.Exec("UPDATE tasks SET status='cancelled' WHERE id=?", result.TargetTask.ID); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			for _, ident := range []string{"target", "other"} {
				if err := s.InsertProject(context.Background(), fixtureProject(ident)); err != nil {
					t.Fatal(err)
				}
			}
			tt.setup(t, s)
			issues, err := s.TaskIssues(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			got := []row{}
			for _, project := range issues {
				item := row{project: project.ProjectIdent}
				for _, task := range project.Tasks {
					if task.TaskID == "" || task.SourceTaskID == "" || task.Title != "Build dependency" || task.CreatedAt == 0 {
						t.Errorf("incomplete task issue: %#v", task)
					}
					item.sources, item.reasons = append(item.sources, task.SourceProjectIdent), append(item.reasons, task.Reason)
				}
				if project.LastRunnerHostname != nil {
					item.host = *project.LastRunnerHostname
				}
				if (project.LastRunnerSeenAt != nil) != (item.host != "") {
					t.Errorf("last runner time and hostname disagree: %#v", project)
				}
				got = append(got, item)
			}
			if !reflect.DeepEqual(got, append([]row{}, tt.want...)) {
				t.Errorf("TaskIssues()\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}
