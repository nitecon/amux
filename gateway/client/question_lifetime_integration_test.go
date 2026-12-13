package client

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
)

// The integrating owner asks how to proceed and then records the merge. The
// task leaves the active state, so its question must leave the open list, and
// a late answer must be accepted instead of returning a conflict.
func TestIntegratingTaskClosesItsOpenQuestion(t *testing.T) {
	ctx := t.Context()
	store, client := schedulingGateway(t)
	const ident = "integrate"
	repository := "example.com/integrate"
	if err := store.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: "internal", Kind: "adhoc", CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPluginEnabled(ctx, "review", false); err != nil {
		t.Fatal(err)
	}
	author := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: ident, Title: "Integrate me", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	update := func(input storage.TaskWorkflowUpdate, origin *agent.Origin) *storage.Task {
		t.Helper()
		raw, err := client.TaskUpdate(ctx, ident, task.ID, input, origin, nil)
		if err != nil {
			t.Fatal(err)
		}
		var result storage.Task
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return &result
	}
	update(storage.TaskWorkflowUpdate{Status: "in_progress"}, &author)
	binding := storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: "amux/" + task.ID, Prefix: "amux/", DefaultBranch: "main", Published: true}
	if _, err := store.BindTaskCheckout(ctx, ident, task.ID, binding, &author); err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 40)
	submitted, err := store.AddTaskComment(ctx, ident, task.ID, author.SessionID, "agent", "Work submitted: "+sha+"\n\nFiles:\n- main.go", nil, &author)
	if err != nil {
		t.Fatal(err)
	}
	action := "Review the work"
	update(storage.TaskWorkflowUpdate{
		Status: "user_review", ReviewAction: &action, Changeset: json.RawMessage(`["main.go"]`), SubmissionCommentID: submitted.ID,
		Submission: &storage.TaskSubmission{Commit: sha, Remote: "origin", Branch: binding.Branch, Target: "main"},
	}, &author)
	if _, err := store.UpdateTaskWorkflow(ctx, ident, task.ID, storage.TaskWorkflowUpdate{Status: "done", Policy: storage.TaskTransitionPolicy{HumanRequest: true}}, nil); err != nil {
		t.Fatal(err)
	}
	if pending := update(storage.TaskWorkflowUpdate{Status: "in_progress"}, &author); !pending.MergePending {
		t.Fatalf("task is not awaiting integration: %+v", pending)
	}
	raw, err := client.AskTaskQuestion(ctx, ident, task.ID, "How should the merge and integration proceed?", nil, &author)
	if err != nil {
		t.Fatal(err)
	}
	var question storage.TaskQuestion
	if err := json.Unmarshal(raw, &question); err != nil {
		t.Fatal(err)
	}
	if open, err := client.OpenProjectTaskQuestions(ctx, ident); err != nil || len(open) != 1 {
		t.Fatalf("open questions before integration = %+v, %v", open, err)
	}
	integrated := update(storage.TaskWorkflowUpdate{MergeResult: &storage.TaskMergeResult{SubmissionCommit: sha, MergedCommit: strings.Repeat("b", 40)}}, &author)
	if storage.IsActiveTaskStatus(integrated.Status) || integrated.MergePending || integrated.WaitingOnUser {
		t.Fatalf("integration result = status %s, pending %v, waiting %v", integrated.Status, integrated.MergePending, integrated.WaitingOnUser)
	}
	if open, err := client.OpenProjectTaskQuestions(ctx, ident); err != nil || len(open) != 0 {
		t.Fatalf("question stayed open after integration: %+v, %v", open, err)
	}
	detail, err := client.TaskDetail(ctx, ident, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	for _, comment := range detail.Comments {
		closed = closed || comment.AuthorType == "system" && strings.HasPrefix(comment.Content, "Question closed without an answer because the task")
	}
	if !closed {
		t.Fatalf("integration did not record the question's closure: %+v", detail.Comments)
	}
	// The live defect: this answer returned HTTP 409 on the integrated task.
	if _, err := client.AnswerTaskQuestion(ctx, ident, task.ID, question.ID, question.Question, "Merge it"); err != nil {
		t.Fatalf("late answer on an integrated task: %v", err)
	}
	after, err := client.Task(ctx, ident, task.ID)
	if err != nil || after.Status != integrated.Status {
		t.Fatalf("late answer moved the integrated task: %+v, %v", after, err)
	}
}

// An owner waiting on the user takes other work, and answering closes the
// question while the waiting task stays with that owner.
func TestWaitingOwnerTakesOtherWorkAndKeepsAnsweredTask(t *testing.T) {
	ctx := t.Context()
	store, client := schedulingGateway(t)
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	waiting, err := store.InsertTask(ctx, storage.TaskInsert{Project: project, Title: "Await a user decision", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.TaskUpdate(ctx, project, waiting.ID, storage.TaskWorkflowUpdate{Status: "in_progress"}, &owner, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := client.AskTaskQuestion(ctx, project, waiting.ID, "Which input?", nil, &owner)
	if err != nil {
		t.Fatal(err)
	}
	var question storage.TaskQuestion
	if err := json.Unmarshal(raw, &question); err != nil {
		t.Fatal(err)
	}
	queued, err := store.InsertTask(ctx, storage.TaskInsert{Project: project, Title: "Independent work", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	last := time.Now().Add(-time.Hour).UnixMilli()
	report := storage.PresenceAgent{ProjectIdent: project, Origin: owner, ExecutionIdle: true, AutoAssign: true, LastActivityAt: &last}
	if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: owner.SessionID, Sequence: 1, Agents: []storage.PresenceAgent{report}}); err != nil {
		t.Fatal(err)
	}
	if err := store.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	other, err := client.Task(ctx, project, queued.ID)
	if err != nil || other.OwnerOrigin == nil || *other.OwnerOrigin != owner {
		t.Fatalf("waiting owner did not receive other work: %+v, %v", other, err)
	}
	if open, err := client.OpenProjectTaskQuestions(ctx, project); err != nil || len(open) != 1 || open[0].ID != question.ID {
		t.Fatalf("assignment disturbed the open question: %+v, %v", open, err)
	}
	if _, err := client.AnswerTaskQuestion(ctx, project, waiting.ID, question.ID, question.Question, "The second one"); err != nil {
		t.Fatal(err)
	}
	answered, err := client.Task(ctx, project, waiting.ID)
	if err != nil || answered.WaitingOnUser || answered.Status != "in_progress" || answered.OwnerOrigin == nil || *answered.OwnerOrigin != owner {
		t.Fatalf("answered task = %+v, %v", answered, err)
	}
	if open, err := client.OpenProjectTaskQuestions(ctx, project); err != nil || len(open) != 0 {
		t.Fatalf("open questions after the answer = %+v, %v", open, err)
	}
}
