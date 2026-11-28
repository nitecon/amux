package storage

import (
	"errors"
	"testing"
	"time"
)

func TestTaskCheckoutBindingFencesOwnerAndPreservesPublication(t *testing.T) {
	ctx := t.Context()
	s, task, owner, target := reassignmentFixture(t, nil, time.Now())
	if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{Status: "in_progress", Changeset: []byte("null")}, &owner); err != nil {
		t.Fatal(err)
	}
	b := TaskCheckoutBinding{Repository: "example.org/project", Remote: "origin", Branch: "amux/" + task.ID, Prefix: "amux/", DefaultBranch: "main"}
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET canonical_remote=? WHERE ident=?", "https://example.org/project.git", task.ProjectIdent); err != nil {
		t.Fatal(err)
	}
	wrongProject := b
	wrongProject.Repository = "example.org/other"
	if _, err := s.BindTaskCheckout(ctx, "tasks", task.ID, wrongProject, &owner); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("unrelated repository: %v", err)
	}
	if _, err := s.BindTaskCheckout(ctx, "tasks", task.ID, b, &target.Origin); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("foreign owner: %v", err)
	}
	if _, err := s.BindTaskCheckout(ctx, "tasks", task.ID, b, &owner); err != nil {
		t.Fatal(err)
	}
	b.Published = true
	if _, err := s.BindTaskCheckout(ctx, "tasks", task.ID, b, &owner); err != nil {
		t.Fatal(err)
	}
	b.Published = false
	actual, err := s.BindTaskCheckout(ctx, "tasks", task.ID, b, &owner)
	if err != nil || !actual.Published {
		t.Fatalf("late retry: %+v %v", actual, err)
	}
	b.Remote = "other"
	if _, err := s.BindTaskCheckout(ctx, "tasks", task.ID, b, &owner); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("changed remote: %v", err)
	}
}
