package hud

import (
	"context"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestLoadedTaskParentKeepsDelegation(t *testing.T) {
	project, id := "other", "linked-task"
	tests := []struct {
		name     string
		from, to *string
	}{
		{"incoming", &project, nil},
		{"outgoing", nil, &project},
		{"ordinary", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows := loadTaskParents(context.Background(), "demo", []storage.TaskSummary{
				{ID: "child", Parent: &storage.TaskParent{ID: "parent", ProjectIdent: "demo"}},
			}, func(context.Context, string, string) (*storage.TaskDetail, error) {
				return &storage.TaskDetail{Task: storage.Task{ID: "parent", DelegatedFromProjectIdent: tt.from, DelegatedToProjectIdent: tt.to, DelegatedFromTaskID: &id, DelegatedToTaskID: &id}}, nil
			})
			parent := rows[1]
			if parent.DelegatedFromProjectIdent != tt.from || parent.DelegatedToProjectIdent != tt.to || parent.DelegatedFromTaskID != &id || parent.DelegatedToTaskID != &id {
				t.Errorf("parent lost delegation fields: %+v", parent)
			}
		})
	}
}

func TestTaskParentStaysVisibleThroughStatusAndSearchFilters(t *testing.T) {
	parent := &storage.TaskParent{ID: "parent", ProjectIdent: "agent-gateway", Title: "Parent in review"}
	items := []storage.TaskSummary{
		{ID: "child", Title: "Queued validation", Status: "todo", Parent: parent},
		{ID: "sibling", Title: "Other subtask", Status: "todo", Parent: parent},
	}
	root := &storage.TaskParent{ID: "sre-root", ProjectIdent: "sre", Title: "Delegation root"}
	calls := 0
	all := loadTaskParents(context.Background(), "agent-gateway", items, func(_ context.Context, project, id string) (*storage.TaskDetail, error) {
		calls++
		if project != parent.ProjectIdent || id != parent.ID {
			t.Fatalf("unexpected parent lookup %s/%s", project, id)
		}
		return &storage.TaskDetail{Task: storage.Task{ID: id, Title: parent.Title, Status: "user_review", Parent: root}}, nil
	})
	visible := groupTaskRows(includeTaskParents(FilterTasks(all, "queued validation"), all))
	if calls != 1 || len(visible) != 2 || visible[0].ID != parent.ID ||
		visible[0].Status != "user_review" || visible[0].Parent != root || visible[1].ID != "child" {
		t.Fatalf("expected review parent above matching queued child, got %+v (%d lookups)", visible, calls)
	}
}
