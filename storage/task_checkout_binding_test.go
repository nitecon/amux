package storage

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestTaskCheckoutBindingUsesDefaultAfterParentCompletesWithoutChanges(t *testing.T) {
	ctx := t.Context()
	s, parent, owner, _ := reassignmentFixture(t, nil, time.Now())
	child, err := s.CreateTaskSubtask(ctx, TaskSubtaskInsert{
		ParentProject: parent.ProjectIdent, ParentID: parent.ID, Title: "Follow up", Reporter: "test",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTask(ctx, child.ProjectIdent, child.ID, "in_progress", &owner); err != nil {
		t.Fatal(err)
	}
	binding := TaskCheckoutBinding{
		Repository: "example.org/project", Remote: "origin", Prefix: "amux/", Branch: "amux/" + child.ID, DefaultBranch: "main",
	}
	if _, err := s.BindTaskCheckout(ctx, child.ProjectIdent, child.ID, binding, &owner); !errors.Is(err, ErrTaskCheckoutPrerequisite) {
		t.Fatalf("unpublished active parent: %v", err)
	}
	if _, err := s.UpdateTaskWorkflow(ctx, parent.ProjectIdent, parent.ID, TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"), Policy: TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	actual, err := s.BindTaskCheckout(ctx, child.ProjectIdent, child.ID, binding, &owner)
	if err != nil || actual.BaseBranch != "main" || actual.IntegrationTarget != "main" || actual.RequiredCommit != "" {
		t.Fatalf("follow-up after no-change completion: %+v, %v", actual, err)
	}
}

func TestTaskCheckoutBindingFencesOwnerAndPreservesPublication(t *testing.T) {
	ctx := t.Context()
	s, task, owner, _ := reassignmentFixture(t, nil, time.Now())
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
	foreign := owner
	foreign.InstanceID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	if _, err := s.BindTaskCheckout(ctx, "tasks", task.ID, b, &foreign); !errors.Is(err, ErrTaskOwnership) {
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

func TestTaskCheckoutBindingWaitsForParentThenKeepsResolvedTarget(t *testing.T) {
	ctx := t.Context()
	s, parent, owner, _ := reassignmentFixture(t, nil, time.Now())
	child, err := s.CreateTaskSubtask(ctx, TaskSubtaskInsert{
		ParentProject: parent.ProjectIdent, ParentID: parent.ID, Title: "Implement child", Reporter: "test",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []*Task{parent, child} {
		if _, err := s.TransitionTask(ctx, task.ProjectIdent, task.ID, "in_progress", &owner); err != nil {
			t.Fatal(err)
		}
	}
	newBinding := func(task *Task, published bool) TaskCheckoutBinding {
		return TaskCheckoutBinding{Repository: "example.org/project", Remote: "origin", Branch: "amux/" + task.ID, Prefix: "amux/", DefaultBranch: "main", Published: published}
	}
	if _, err := s.BindTaskCheckout(ctx, child.ProjectIdent, child.ID, newBinding(child, false), &owner); !errors.Is(err, ErrTaskCheckoutPrerequisite) {
		t.Fatalf("child without parent's publication: %v", err)
	}
	if got, err := s.TaskCheckoutBinding(ctx, child.ProjectIdent, child.ID); err != nil || got != nil {
		t.Fatalf("waiting persisted a guessed destination: %+v %v", got, err)
	}
	published, err := s.BindTaskCheckout(ctx, parent.ProjectIdent, parent.ID, newBinding(parent, true), &owner)
	if err != nil {
		t.Fatal(err)
	}
	childBinding, err := s.BindTaskCheckout(ctx, child.ProjectIdent, child.ID, newBinding(child, false), &owner)
	if err != nil || childBinding.BaseBranch != published.Branch || childBinding.IntegrationTarget != published.Branch {
		t.Fatalf("child base and target: %+v %v", childBinding, err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='done' WHERE id=?", parent.ID); err != nil {
		t.Fatal(err)
	}
	replay, err := s.BindTaskCheckout(ctx, child.ProjectIdent, child.ID, newBinding(child, true), &owner)
	if err != nil || replay.BaseBranch != published.Branch || replay.IntegrationTarget != published.Branch {
		t.Fatalf("publication changed a durable resolution: %+v %v", replay, err)
	}
}

func TestTaskCheckoutBindingResolvesLegacyCompletedParentAndReview(t *testing.T) {
	ctx := t.Context()
	s, parent, owner, _ := reassignmentFixture(t, nil, time.Now())
	const commit = "1111111111111111111111111111111111111111"
	if _, err := s.AddTaskComment(ctx, parent.ProjectIdent, parent.ID, "fixture", "agent", "Work submitted: "+commit+"\n\nFiles:\n- a.txt", nil, &owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='done' WHERE id=?", parent.ID); err != nil {
		t.Fatal(err)
	}
	for _, labels := range [][]string{nil, {"task-review"}} {
		child, err := s.CreateTaskSubtask(ctx, TaskSubtaskInsert{
			ParentProject: parent.ProjectIdent, ParentID: parent.ID, Title: "Follow up", Reporter: "test", Labels: labels,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.TransitionTask(ctx, child.ProjectIdent, child.ID, "in_progress", &owner); err != nil {
			t.Fatal(err)
		}
		binding, err := s.BindTaskCheckout(ctx, child.ProjectIdent, child.ID, TaskCheckoutBinding{
			Repository: "example.org/project", Remote: "origin", Prefix: "amux/", Branch: "amux/" + child.ID, DefaultBranch: "main",
		}, &owner)
		if err != nil || binding.BaseBranch != "main" || binding.RequiredCommit != commit || binding.IntegrationTarget != "main" {
			t.Fatalf("legacy follow-up for %v: %+v %v", labels, binding, err)
		}
	}
}

func TestLateReviewResolvesCompletedWorkCommit(t *testing.T) {
	ctx := t.Context()
	s, source, owner, _ := reassignmentFixture(t, nil, time.Now())
	if _, err := s.TransitionTask(ctx, source.ProjectIdent, source.ID, "in_progress", &owner); err != nil {
		t.Fatal(err)
	}
	binding, err := s.BindTaskCheckout(ctx, source.ProjectIdent, source.ID, TaskCheckoutBinding{
		Repository: "example.org/project", Remote: "origin", Prefix: "work/", Branch: "work/" + source.ID,
		DefaultBranch: "main", Published: true,
	}, &owner)
	if err != nil {
		t.Fatal(err)
	}
	const completed = "1111111111111111111111111111111111111111"
	done, err := s.CompleteTaskWork(ctx, source.ProjectIdent, source.ID, completed, &owner)
	if err != nil || done.Status != "done" || done.TaskType != "software" {
		t.Fatalf("complete work: %+v %v", done, err)
	}
	review, err := s.CreateTaskSubtask(ctx, TaskSubtaskInsert{
		ParentProject: source.ProjectIdent, ParentID: source.ID, Title: "Review landed work", Reporter: "test", Labels: []string{"task-review"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTask(ctx, review.ProjectIdent, review.ID, "in_progress", &owner); err != nil {
		t.Fatal(err)
	}
	actual, err := s.BindTaskCheckout(ctx, review.ProjectIdent, review.ID, TaskCheckoutBinding{
		Repository: binding.Repository, Remote: "origin", Prefix: "work/", Branch: "work/" + review.ID, DefaultBranch: "main",
	}, &owner)
	if err != nil || actual.BaseBranch != "main" || actual.RequiredCommit != completed || actual.IntegrationTarget != "main" {
		t.Fatalf("late review against completed source: %+v %v", actual, err)
	}
}
