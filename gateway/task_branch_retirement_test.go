package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestTaskBranchRetirementHTTPFencesAndResumesFollowups(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "tasks.db")
	store, err := storage.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.InsertProject(context.Background(), storage.Project{Ident: "tasks", ChannelName: "none", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(store, "task-key")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := store.InsertTask(t.Context(), storage.TaskInsert{Project: "tasks", Title: "Completed source", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const commit = "1111111111111111111111111111111111111111"
	branch := "amux/" + parent.ID
	submission, _ := json.Marshal(storage.TaskSubmission{Commit: commit, Remote: "origin", Branch: branch, Target: "main"})
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(t.Context(), "UPDATE tasks SET status='done' WHERE id=?", parent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO task_integrations(task_id,submission_json,pending,merged_commit) VALUES(?,?,0,?)`, parent.ID, submission, commit); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO task_checkout_bindings(task_id,repository,remote,branch,prefix,default_branch,large_repository,published) VALUES(?,?,?,?,?,?,0,1)`, parent.ID, "example.org/project", "origin", branch, "amux/", "main"); err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + parent.ID + "/branch-retirement"
	begin := `{"branch":"` + branch + `","expected_commit":"` + commit + `"}`
	res := taskRequest(handler, http.MethodPut, path, begin, nil)
	var intent storage.TaskBranchRetirement
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &intent) != nil || intent.State != "pending" {
		t.Fatalf("begin: %d %s", res.Code, res.Body.String())
	}
	res = taskRequest(handler, http.MethodGet, "/v1/projects/tasks/task-branch-retirements", "", nil)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), parent.ID) {
		t.Fatalf("pending listing: %d %s", res.Code, res.Body.String())
	}
	finish := `{"branch":"` + branch + `","expected_commit":"` + commit + `","deleted":true}`
	res = taskRequest(handler, http.MethodPut, path, finish, nil)
	if res.Code != http.StatusNoContent {
		t.Fatalf("finish: %d %s", res.Code, res.Body.String())
	}
}
