package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestTaskCheckoutBindingHTTP(t *testing.T) {
	store, handler := taskAPI(t)
	actor := apiActor()
	task, err := store.InsertTask(t.Context(), storage.TaskInsert{Project: "tasks", Title: "Publish task branch", Reporter: "user"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID
	if res := taskRequest(handler, http.MethodPatch, path, `{"status":"in_progress"}`, actor); res.Code != http.StatusOK {
		t.Fatalf("claim: %d %s", res.Code, res.Body.String())
	}
	path += "/checkout-binding"
	if res := taskRequest(handler, http.MethodGet, path, "", nil); res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != "null" {
		t.Fatalf("unbound: %d %s", res.Code, res.Body.String())
	}
	binding := storage.TaskCheckoutBinding{Repository: "example.org/demo", Remote: "origin", Branch: "main", DefaultBranch: "main", LargeRepository: true, Published: true}
	body, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	binding.BaseBranch, binding.IntegrationTarget = "main", "main"
	for _, method := range []string{http.MethodPut, http.MethodGet} {
		input := ""
		if method == http.MethodPut {
			input = string(body)
		}
		res := taskRequest(handler, method, path, input, actor)
		var read storage.TaskCheckoutBinding
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &read) != nil || read != binding {
			t.Fatalf("%s: %d %s", method, res.Code, res.Body.String())
		}
	}
}
