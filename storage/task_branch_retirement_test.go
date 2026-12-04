package storage

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
)

const retirementCommit = "1111111111111111111111111111111111111111"

func TestTaskBranchRetirementFencesChildUntilDeletionAndSurvivesRetry(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	parent := makeTask(t, s, nil)
	prepareRetirementTask(t, s, parent.ID)
	intent, err := s.BeginTaskBranchRetirement(ctx, parent.ProjectIdent, parent.ID, "amux/"+parent.ID, retirementCommit, nil)
	if err != nil || intent == nil || intent.State != "pending" {
		t.Fatalf("begin intent=%+v err=%v", intent, err)
	}
	if _, err := s.CreateTaskSubtask(ctx, TaskSubtaskInsert{ParentProject: parent.ProjectIdent, ParentID: parent.ID, Title: "racing child", Reporter: "test"}, nil); !errors.Is(err, ErrTaskBranchRetiring) {
		t.Fatalf("child attached during retirement: %v", err)
	}
	intent, err = s.BeginTaskBranchRetirement(ctx, parent.ProjectIdent, parent.ID, "amux/"+parent.ID, retirementCommit, nil)
	if err != nil || intent.State != "pending" {
		t.Fatalf("retry intent=%+v err=%v", intent, err)
	}
	if err := s.FinishTaskBranchRetirement(ctx, parent.ProjectIdent, parent.ID, "amux/"+parent.ID, retirementCommit, true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTaskSubtask(ctx, TaskSubtaskInsert{ParentProject: parent.ProjectIdent, ParentID: parent.ID, Title: "follow-up", Reporter: "test"}, nil); err != nil {
		t.Fatalf("follow-up from completed parent was blocked: %v", err)
	}
	if got, err := s.PendingTaskBranchRetirements(ctx, parent.ProjectIdent); err != nil || len(got) != 0 {
		t.Fatalf("pending after finish=%+v err=%v", got, err)
	}
}

func TestTaskBranchRetirementSerializesChildAttachmentRace(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	parent := makeTask(t, s, nil)
	prepareRetirementTask(t, s, parent.ID)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var beginErr, childErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, beginErr = s.BeginTaskBranchRetirement(ctx, parent.ProjectIdent, parent.ID, "amux/"+parent.ID, retirementCommit, nil)
	}()
	go func() {
		defer wg.Done()
		<-start
		_, childErr = s.CreateTaskSubtask(ctx, TaskSubtaskInsert{ParentProject: parent.ProjectIdent, ParentID: parent.ID, Title: "race", Reporter: "test"}, nil)
	}()
	close(start)
	wg.Wait()
	if beginErr == nil && errors.Is(childErr, ErrTaskBranchRetiring) {
		return
	}
	if childErr == nil && errors.Is(beginErr, ErrTaskBranchRetirementConflict) {
		return
	}
	t.Fatalf("race did not serialize to a safe outcome: begin=%v child=%v", beginErr, childErr)
}

func TestTaskBranchRetirementBlocksNewBindingsToRetiredReferences(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	parent := makeTask(t, s, nil)
	prepareRetirementTask(t, s, parent.ID)
	if _, err := s.BeginTaskBranchRetirement(ctx, parent.ProjectIdent, parent.ID, "amux/"+parent.ID, retirementCommit, nil); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := CheckTaskBranchRetirement(ctx, tx, "example.org/project", "amux/"+parent.ID); !errors.Is(err, ErrTaskBranchRetiring) {
		t.Fatalf("new binding to retiring branch was allowed: %v", err)
	}
}

func prepareRetirementTask(t *testing.T, s *Store, id string) {
	t.Helper()
	ctx := context.Background()
	branch := "amux/" + id
	submission, _ := json.Marshal(TaskSubmission{Commit: retirementCommit, Remote: "origin", Branch: branch, Target: "main"})
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='done' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO task_integrations(task_id,submission_json,pending,merged_commit) VALUES(?,?,0,?)`, id, submission, retirementCommit); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO task_checkout_bindings(task_id,repository,remote,branch,prefix,default_branch,large_repository,published) VALUES(?,?,?,?,?,?,0,1)`, id, "example.org/project", "origin", branch, "amux/", "main"); err != nil {
		t.Fatal(err)
	}
}
