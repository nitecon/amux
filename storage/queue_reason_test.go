package storage

import (
	"context"
	"encoding/json"
	"testing"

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
