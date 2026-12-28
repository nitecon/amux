package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestAssignTaskChecksMachineReservationReceipt(t *testing.T) {
	const taskID = "66666666-6666-4666-8666-666666666666"
	target := storage.TaskMachineTarget{MachineID: "machine-1", Provider: "claude"}
	for _, test := range []struct {
		name      string
		provider  string
		wantError bool
	}{
		{name: "matching receipt", provider: "claude"},
		{name: "different provider", provider: "codex", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			posts := 0
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts++
				if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/demo/tasks/"+taskID+"/assign" ||
					r.Header.Get("X-Agent-Session-Id") != "" || r.Header.Get("X-Agent-Id") != "" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				var input struct {
					Target storage.TaskMachineTarget `json:"target"`
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Target != target {
					t.Errorf("target = %+v, %v", input.Target, err)
				}
				recipient := target
				recipient.Provider = test.provider
				routing, _ := json.Marshal(storage.TaskRouting{Mode: "machine", Target: &recipient})
				_ = json.NewEncoder(w).Encode(storage.Task{ID: taskID, ProjectIdent: "demo", Status: "todo", Routing: routing})
			}))
			defer host.Close()
			client, err := New(host.URL, "key", host.Client())
			if err != nil {
				t.Fatal(err)
			}
			assigned, err := client.AssignTask(t.Context(), "demo", taskID, target)
			if test.wantError {
				if err == nil || !strings.Contains(err.Error(), "assignment receipt") {
					t.Fatalf("receipt error = %v", err)
				}
			} else if err != nil || assigned.OwnerOrigin != nil {
				t.Fatalf("reservation = %+v, %v", assigned, err)
			}
			if posts != 1 {
				t.Fatalf("requests = %d, want 1", posts)
			}
		})
	}
}
