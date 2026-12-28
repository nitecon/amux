package client

import (
	"context"
	"encoding/json"
	"github.com/nitecon/amux/storage"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTaskAgentsChecksCheckoutBindingAndFiltersDirectoryOnce(t *testing.T) {
	remote := "github.com/example/project"
	windows := storage.TaskMachineCapacity{Target: storage.TaskMachineTarget{MachineID: "windows-machine", Provider: "codex"}, OS: "windows", Hostname: ptrString("remote host"), FreeSlots: 2}
	linux := storage.TaskMachineCapacity{Target: storage.TaskMachineTarget{MachineID: "linux-machine", Provider: "codex"}, OS: "linux", FreeSlots: 1}
	busy := storage.TaskMachineCapacity{Target: storage.TaskMachineTarget{MachineID: "busy-machine", Provider: "codex"}, OS: "windows"}
	var projectsCalls, targetsCalls int
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected mutation: %s %s", r.Method, r.URL)
		}
		switch r.URL.Path {
		case "/v1/projects":
			projectsCalls++
			_ = json.NewEncoder(w).Encode([]storage.ProjectOverview{{Project: storage.Project{Ident: "demo", CanonicalRemote: &remote}}})
		case "/v1/projects/demo/task-targets":
			targetsCalls++
			_ = json.NewEncoder(w).Encode(storage.TargetDirectory{CanonicalRemote: &remote, Machines: []storage.TaskMachineCapacity{windows, linux, busy}})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	client, err := New(host.URL, "key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.TaskAgents(context.Background(), "demo", "https://github.com/example/project.git", "windows")
	if err != nil {
		t.Fatal(err)
	}
	if projectsCalls != 1 || targetsCalls != 1 || len(got) != 1 {
		t.Fatalf("requests projects=%d targets=%d; targets=%+v", projectsCalls, targetsCalls, got)
	}
	if got[0].Target != windows.Target || got[0].FreeSlots != 2 || got[0].Hostname == nil || *got[0].Hostname != "remote host" {
		t.Fatalf("remote target metadata was not preserved: %+v", got[0])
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
