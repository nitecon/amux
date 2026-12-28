package client

import (
	"context"
	"encoding/json"
	"github.com/nitecon/amux/storage"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestTaskAgentsChecksCheckoutBindingAndListsEveryMachineOnce(t *testing.T) {
	remote := "github.com/example/project"
	host := "remote host"
	// The Windows machine is at its limit and offers two providers. It ranks
	// after the Linux machine but arrives first in the directory.
	directory := storage.TargetDirectory{CanonicalRemote: &remote, Machines: []storage.TaskMachineCapacity{
		{Target: storage.TaskMachineTarget{MachineID: "windows-machine", Provider: "codex"}, OS: "windows", Hostname: &host, Rank: 2, MaxTaskAgents: 5, RunningTaskAgents: 5, HasCheckout: true},
		{Target: storage.TaskMachineTarget{MachineID: "linux-machine", Provider: "codex"}, OS: "linux", FreeSlots: 49, Rank: 1, MaxTaskAgents: 50, RunningTaskAgents: 1},
		{Target: storage.TaskMachineTarget{MachineID: "windows-machine", Provider: "claude"}, OS: "windows", Hostname: &host, Rank: 2, MaxTaskAgents: 5, RunningTaskAgents: 5, HasCheckout: true},
	}}
	windows := TaskAgentMachine{MachineID: "windows-machine", Hostname: &host, OS: "windows", Providers: []string{"claude", "codex"}, Rank: 2, MaxTaskAgents: 5, RunningTaskAgents: 5, HasCheckout: true}
	linux := TaskAgentMachine{MachineID: "linux-machine", OS: "linux", Providers: []string{"codex"}, Rank: 1, MaxTaskAgents: 50, RunningTaskAgents: 1, FreeTaskAgents: 49}
	tests := []struct {
		name string
		os   string
		want []TaskAgentMachine
	}{
		{name: "every machine in rank order with busy machines included", os: "", want: []TaskAgentMachine{linux, windows}},
		{name: "os filter keeps the busy windows machine", os: "windows", want: []TaskAgentMachine{windows}},
		{name: "os without machines", os: "macos", want: []TaskAgentMachine{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var projectsCalls, targetsCalls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected mutation: %s %s", r.Method, r.URL)
				}
				switch r.URL.Path {
				case "/v1/projects":
					projectsCalls++
					_ = json.NewEncoder(w).Encode([]storage.ProjectOverview{{Project: storage.Project{Ident: "demo", CanonicalRemote: &remote}}})
				case "/v1/projects/demo/task-targets":
					targetsCalls++
					_ = json.NewEncoder(w).Encode(directory)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client, err := New(server.URL, "key", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.TaskAgents(context.Background(), "demo", "https://github.com/example/project.git", tt.os)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("TaskAgents(os=%q)\n Recv: %#v, %v\n Want %#v", tt.os, got, err, tt.want)
			}
			if projectsCalls != 1 || targetsCalls != 1 {
				t.Errorf("TaskAgents requests\n Recv: %#v\n Want %#v", [2]int{projectsCalls, targetsCalls}, [2]int{1, 1})
			}
		})
	}
}

func TestTaskAgentsRejectsMismatchedDirectoryBinding(t *testing.T) {
	projectRemote, directoryRemote := "github.com/example/project", "github.com/other/project"
	var targetCalls int
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/projects":
			_ = json.NewEncoder(w).Encode([]storage.ProjectOverview{{Project: storage.Project{Ident: "demo", CanonicalRemote: &projectRemote}}})
		case "/v1/projects/demo/task-targets":
			targetCalls++
			_ = json.NewEncoder(w).Encode(storage.TargetDirectory{CanonicalRemote: &directoryRemote})
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	defer host.Close()
	client, err := New(host.URL, "key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.TaskAgents(context.Background(), "demo", projectRemote, ""); err == nil {
		t.Fatal("mismatched target directory binding was accepted")
	}
	if targetCalls != 1 {
		t.Fatalf("target directory requests=%d", targetCalls)
	}
}
