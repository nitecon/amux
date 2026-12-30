package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/worker/identity/agent"
)

func taskStore(t *testing.T) *Store {
	t.Helper()
	s := testStore(t)
	if err := s.InsertProject(context.Background(), fixtureProject("tasks")); err != nil {
		t.Fatal(err)
	}
	return s
}
func taskActor() *agent.Origin {
	return &agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
}
func makeTask(t *testing.T, s *Store, origin *agent.Origin) *Task {
	t.Helper()
	task, err := s.InsertTask(context.Background(), TaskInsert{Project: "tasks", Title: "Work", Reporter: "fixture"}, origin)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestTaskDelegationReadFields(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	if err := s.InsertProject(ctx, fixtureProject("target")); err != nil {
		t.Fatal(err)
	}
	parent := makeTask(t, s, taskActor())
	result, err := s.DelegateTask(ctx, TaskDelegationInput{SourceProject: "tasks", TargetProject: "target", Title: "Delegated work", Reporter: "fixture", ParentID: &parent.ID}, taskActor())
	if err != nil {
		t.Fatal(err)
	}
	normal := makeTask(t, s, taskActor())
	tests := []struct{ name, project, id, from, fromID string }{
		{"target", "target", result.TargetTask.ID, "tasks", result.SourceTask.ID},
		{"source", "tasks", result.SourceTask.ID, "", ""},
		{"ordinary", "tasks", normal.ID, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detail, err := s.Task(ctx, tt.project, tt.id)
			if err != nil || detail == nil {
				t.Fatalf("detail: %v", err)
			}
			list, err := s.Tasks(ctx, tt.project, []string{"todo"}, true)
			if err != nil {
				t.Fatal(err)
			}
			var summary *TaskSummary
			for i := range list {
				if list[i].ID == tt.id {
					summary = &list[i]
				}
			}
			if summary == nil {
				t.Fatal("task missing from list")
			}
			for _, value := range []any{detail.Task, summary} {
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]any
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				for key, want := range map[string]string{"delegated_from_project_ident": tt.from, "delegated_from_task_id": tt.fromID} {
					got := fields[key]
					if (want == "" && got != nil) || (want != "" && got != want) {
						t.Errorf("%s\n Recv: %#v\n Want %#v", key, got, want)
					}
				}
			}
		})
	}
}

func TestTaskCreationReservationAndSnapshots(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	actor := taskActor()
	wake := s.TaskEventChanges()
	task := makeTask(t, s, actor)
	if task.Status != "todo" || task.Rank != 1 || task.TaskType != "general" || task.OwnerOrigin == nil || *task.OwnerOrigin != *actor || task.StartedAt != nil {
		t.Fatalf("creation %+v", task)
	}
	select {
	case <-wake:
	default:
		t.Fatal("task commit did not announce event")
	}
	events, err := s.TaskEvents(ctx, EventQuery{})
	if err != nil || len(events) != 1 || events[0].Kind != "task_created" || events[0].Origin == nil || *events[0].Origin != *actor {
		t.Fatalf("events %+v, %v", events, err)
	}
	var snapshot Task
	if err := json.Unmarshal(events[0].Task, &snapshot); err != nil || snapshot.ID != task.ID || snapshot.OwnerOrigin == nil {
		t.Fatalf("snapshot %+v, %v", snapshot, err)
	}
	opposite, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Windows only", Reporter: "fixture", Labels: []string{"os:windows"}}, actor)
	if err != nil || opposite.OwnerOrigin != nil || opposite.OwnerAgentID != nil || opposite.Rank != 2 {
		t.Fatalf("wrong-OS reservation %+v, %v", opposite, err)
	}
}

// Claim/release portion of Rust task_events.rs::exact_owner_session_and_instance_fence_shared_machine_and_legacy.
func TestExactTaskClaimAndRelease(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	task := makeTask(t, s, nil)
	actor := taskActor()
	claimed, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", actor)
	if err != nil || claimed.Status != "in_progress" || claimed.StartedAt == nil || claimed.OwnerOrigin == nil || *claimed.OwnerOrigin != *actor {
		t.Fatalf("claim %+v, %v", claimed, err)
	}
	for _, change := range []string{"session", "instance"} {
		other := *actor
		if change == "session" {
			other.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		} else {
			other.InstanceID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		}
		for _, status := range []string{"in_progress", "todo"} {
			if _, err := s.TransitionTask(ctx, "tasks", task.ID, status, &other); !errors.Is(err, ErrTaskOwnership) {
				t.Fatalf("%s changed %s: %v", change, status, err)
			}
		}
	}
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "todo", nil); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("anonymous release: %v", err)
	}
	released, err := s.TransitionTask(ctx, "tasks", task.ID, "todo", actor)
	if err != nil || released.OwnerOrigin != nil || released.OwnerAgentID != nil || released.StartedAt != nil {
		t.Fatalf("release %+v, %v", released, err)
	}
	events, err := s.TaskEvents(ctx, EventQuery{})
	if err != nil || len(events) != 3 || events[0].Kind != "task_unclaimed" || events[1].Kind != "task_assigned" {
		t.Fatalf("release event %+v, %v", events, err)
	}
}

func TestTaskCommentsKeepExactActorAndCapUnicode(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	task := makeTask(t, s, nil)
	actor := taskActor()
	comment, err := s.AddTaskComment(ctx, "tasks", task.ID, "worker", "agent", "Updated", nil, actor)
	if err != nil || comment.Origin == nil || *comment.Origin != *actor {
		t.Fatalf("comment %+v, %v", comment, err)
	}
	detail, err := s.Task(ctx, "TASKS", task.ID)
	if err != nil || detail == nil || len(detail.Comments) != 1 || detail.Task.OwnerOrigin != nil {
		t.Fatalf("detail %+v, %v", detail, err)
	}
	events, err := s.TaskEvents(ctx, EventQuery{})
	if err != nil || events[0].Kind != "task_commented" || events[0].Comment == nil {
		t.Fatalf("comment event %+v, %v", events, err)
	}
	if _, err := s.AddTaskComment(ctx, "other", task.ID, "worker", "agent", "cross-project", nil, actor); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("cross-project comment %v", err)
	}
	if _, err := s.AddTaskComment(ctx, "tasks", task.ID, "worker", "robot", "bad", nil, actor); err == nil {
		t.Fatal("invalid author accepted")
	}
}

func TestTaskMutationRollsBackJournalAndOrigin(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	actor := taskActor()
	wake := s.TaskEventChanges()
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fixture_fail_task AFTER INSERT ON tasks BEGIN SELECT RAISE(ABORT,'fixture'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Rolled back", Reporter: "fixture"}, actor); err == nil {
		t.Fatal("failing insertion committed")
	}
	var events, tasks int
	var origin *string
	s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_events").Scan(&events)
	s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks").Scan(&tasks)
	if err := s.db.QueryRowContext(ctx, "SELECT origin_json FROM task_mutation_context WHERE id=1").Scan(&origin); err != nil || origin != nil || events != 0 || tasks != 0 {
		t.Fatalf("rollback leaked actor/state: %v, %d, %d, %v", origin, events, tasks, err)
	}
	select {
	case <-wake:
		t.Fatal("rollback woke subscribers")
	default:
	}
}

func TestTaskGoalAndReleaseConfirmationAreTransactional(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	goal := "release"
	task, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Goal work", Reporter: "fixture", Goal: &goal}, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := taskActor()
	if _, err := s.ApplyTaskTransition(ctx, "tasks", task.ID, "in_progress", actor, TaskTransitionPolicy{CheckGoal: true, SelectedGoal: "other"}); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("wrong goal claimed: %v", err)
	}
	if _, err := s.ApplyTaskTransition(ctx, "tasks", task.ID, "in_progress", actor, TaskTransitionPolicy{CheckGoal: true, SelectedGoal: goal}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyTaskTransition(ctx, "tasks", task.ID, "todo", actor, TaskTransitionPolicy{RequireChangeset: true}); !errors.Is(err, ErrTaskChangeset) {
		t.Fatalf("missing declaration released: %v", err)
	}
	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || detail.Task.Status != "in_progress" {
		t.Fatalf("failed declaration changed state: %+v, %v", detail, err)
	}
	if _, err := s.ApplyTaskTransition(ctx, "tasks", task.ID, "todo", actor, TaskTransitionPolicy{RequireChangeset: true, ConfirmedNoChanges: true}); err != nil {
		t.Fatal(err)
	}
}

// Rust db.rs::task_goal_names_normalize_and_fit_session_context.
func TestTaskGoalNames(t *testing.T) {
	for _, value := range []string{"  release  ", "  ", strings.Repeat("é", 64)} {
		goal, err := NormalizeTaskGoal(&value)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(value) == "" && goal != nil {
			t.Fatal("blank goal retained")
		}
	}
	for _, value := range []string{strings.Repeat("é", 65), "release\nother"} {
		if _, err := NormalizeTaskGoal(&value); err == nil {
			t.Fatal("invalid goal accepted")
		}
	}
}

func TestConcurrentTaskClaimsHaveOneOwner(t *testing.T) {
	s := taskStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	task := makeTask(t, s, nil)
	first := taskActor()
	second := *first
	second.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, actor := range []*agent.Origin{first, &second} {
		go func(actor *agent.Origin) {
			<-start
			_, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", actor)
			results <- err
		}(actor)
	}
	close(start)
	won, lost := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			won++
		} else if errors.Is(err, ErrTaskOwnership) {
			lost++
		} else {
			t.Fatalf("claim failed unexpectedly: %v", err)
		}
	}
	if won != 1 || lost != 1 {
		t.Fatalf("claims: %d winners, %d ownership conflicts", won, lost)
	}
}

func TestSubtaskSnapshotAndProjectScope(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	parent := makeTask(t, s, nil)
	child, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Child", Reporter: "fixture", ParentID: &parent.ID}, taskActor())
	if err != nil || child.Parent == nil || child.Parent.ID != parent.ID {
		t.Fatalf("child %+v, %v", child, err)
	}
	events, err := s.TaskEvents(ctx, EventQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var snapshot Task
	if err := json.Unmarshal(events[0].Task, &snapshot); err != nil || snapshot.Parent == nil || snapshot.Parent.ID != parent.ID {
		t.Fatalf("parent not published atomically: %+v, %v", snapshot, err)
	}
	if err := s.InsertProject(ctx, fixtureProject("other")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertTask(ctx, TaskInsert{Project: "other", Title: "Wrong project", Reporter: "fixture", ParentID: &parent.ID}, nil); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("cross-project parent accepted: %v", err)
	}
}

func TestLegacyClaimCannotBeTakenByMachineLabel(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	task := makeTask(t, s, nil)
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET owner_agent_id='shared-machine',owner_origin_json=NULL,status='in_progress' WHERE id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "todo", taskActor()); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("legacy claim bypassed: %v", err)
	}
}

func TestTaskCommentUnicodeLimit(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	task := makeTask(t, s, nil)
	comment, err := s.AddTaskComment(ctx, "tasks", task.ID, "worker", "agent", strings.Repeat("🦀", 20000), nil, taskActor())
	if err != nil || len(comment.Content) > 65536 || !utf8.ValidString(comment.Content) || !strings.HasSuffix(comment.Content, "\n…[truncated]") {
		t.Fatalf("comment not bounded: %v", err)
	}
	host := "bad\nhost"
	if _, err := s.AddTaskComment(ctx, "tasks", task.ID, "worker", "agent", "bad host", &host, taskActor()); err == nil {
		t.Fatal("invalid hostname accepted")
	}
	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || len(detail.Comments) != 1 {
		t.Fatalf("failed comment persisted: %+v, %v", detail, err)
	}
}

// Rust db.rs::task_detail_recent_keeps_newest_comments_in_order_with_full_count.
func TestTaskRecentCommentsPreserveHistoryAndOrder(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	task := makeTask(t, s, nil)
	large := strings.Repeat("x", 80000)
	for _, fixture := range []struct{ id, content string }{{"z-first", "First"}, {"a-second", large}, {"m-third", "Third"}} {
		if _, err := s.db.ExecContext(ctx, "INSERT INTO task_comments(id,task_id,author,author_type,content,created_at) VALUES(?,?,'fixture','user',?,1)", fixture.id, task.ID, fixture.content); err != nil {
			t.Fatal(err)
		}
	}
	two := uint64(2)
	detail, err := s.TaskRecent(ctx, "tasks", task.ID, &two)
	if err != nil || detail == nil || len(detail.Comments) != 2 || detail.CommentCount != 3 || detail.Comments[0].ID != "a-second" || detail.Comments[1].ID != "m-third" || len(detail.Comments[0].Content) > 65536 {
		t.Fatalf("recent %+v, %v", detail, err)
	}
	zero := uint64(0)
	detail, err = s.TaskRecent(ctx, "tasks", task.ID, &zero)
	if err != nil || len(detail.Comments) != 0 || detail.CommentCount != 3 {
		t.Fatalf("zero %+v, %v", detail, err)
	}
	detail, err = s.Task(ctx, "tasks", task.ID)
	if err != nil || len(detail.Comments) != 3 || len(detail.Comments[1].Content) != len(large) {
		t.Fatal("unlimited read changed persisted history")
	}
}

func TestTaskListRanksCountsAndDoneRetention(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	first := makeTask(t, s, nil)
	second := makeTask(t, s, nil)
	if _, err := s.AddTaskComment(ctx, "tasks", first.ID, "fixture", "user", "One", nil, nil); err != nil {
		t.Fatal(err)
	}
	list, err := s.Tasks(ctx, "TASKS", []string{"todo"}, false)
	if err != nil || len(list) != 2 || list[0].ID != first.ID || list[1].ID != second.ID || list[0].CommentCount != 1 {
		t.Fatalf("queue %+v, %v", list, err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='done',done_at=1 WHERE id=?", first.ID); err != nil {
		t.Fatal(err)
	}
	list, err = s.Tasks(ctx, "tasks", []string{"done"}, false)
	if err != nil || len(list) != 0 {
		t.Fatalf("stale done listed: %+v, %v", list, err)
	}
	list, err = s.Tasks(ctx, "tasks", []string{"done"}, true)
	if err != nil || len(list) != 1 || list[0].ID != first.ID {
		t.Fatalf("explicit history unavailable: %+v, %v", list, err)
	}
}

// Rust task_types.rs::migration_preserves_existing_reviews_and_new_creation_defaults_to_general.
func TestLegacyTaskTypeMigrationPreservesReviewClassification(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-task.db")
	ctx := context.Background()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertProject(ctx, fixtureProject("tasks")); err != nil {
		t.Fatal(err)
	}
	old := makeTask(t, s, nil)
	if _, err := s.db.ExecContext(ctx, "ALTER TABLE tasks DROP COLUMN task_type"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	detail, err := s.Task(ctx, "tasks", old.ID)
	if err != nil || detail == nil || detail.Task.TaskType != "software" {
		t.Fatalf("legacy classification %+v, %v", detail, err)
	}
	fresh := makeTask(t, s, nil)
	if fresh.TaskType != "general" {
		t.Fatalf("new classification %q", fresh.TaskType)
	}
}

func TestAgentCommentsReachTheTaskOwnerOfAnyProjectTask(t *testing.T) {
	tests := []struct {
		name      string
		commenter string // owner, chat, peer, outsider or user
		owned     bool
		wantErr   error
		// wantPrompt says the comment was queued in the owner's conversation.
		wantPrompt bool
	}{
		{name: "chat agent comments on a task another agent works on", commenter: "chat", owned: true, wantPrompt: true},
		{name: "another task agent comments on an owned task", commenter: "peer", owned: true, wantPrompt: true},
		{name: "owner comment is not sent back to the owner", commenter: "owner", owned: true},
		{name: "user comment wakes its task owner", commenter: "user", owned: true, wantPrompt: true},
		{name: "chat agent comments on an unowned task", commenter: "chat"},
		{name: "agent of another project is rejected", commenter: "outsider", owned: true, wantErr: ErrTaskOwnership},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.Now()
			if err := s.InsertProject(ctx, fixtureProject("other")); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc'"); err != nil {
				t.Fatal(err)
			}
			machine := auth.WithEnrolledMachine(ctx, "11111111-1111-4111-8111-111111111111")
			register := func(project string, slot int, chat bool) agent.Origin {
				t.Helper()
				origin := enrolledOrigin()
				if _, err := s.RegisterTarget(machine, project, TargetRegistration{Origin: origin, Generation: origin.InstanceID, Slot: &slot, Chat: chat}, now); err != nil {
					t.Fatal(err)
				}
				return origin
			}
			agents := map[string]agent.Origin{
				"owner": register("tasks", 1, false), "peer": register("tasks", 2, false),
				"chat": register("tasks", 0, true), "outsider": register("other", 1, false),
			}
			owner := agents["owner"]
			task := makeTask(t, s, nil)
			if tt.owned {
				encoded, _ := json.Marshal(owner)
				if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET owner_agent_id=?,owner_origin_json=? WHERE id=?", owner.SessionID, string(encoded), task.ID); err != nil {
					t.Fatal(err)
				}
				if assignment, err := s.AdoptWorkerTask(machine, "tasks", task.ID, &owner, nil, ""); err != nil || assignment == nil {
					t.Fatalf("adopt task: %+v, %v", assignment, err)
				}
			}
			var comment *TaskComment
			var err error
			if tt.commenter == "user" {
				comment, err = s.AddTaskComment(ctx, "tasks", task.ID, "user", "user", "Please also update the docs", nil, nil)
			} else {
				actor := agents[tt.commenter]
				comment, err = s.AddTaskComment(machine, "tasks", task.ID, actor.SessionID, "agent", "Please also update the docs", nil, &actor)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("AddTaskComment by %s\n Recv: %#v\n Want %#v", tt.commenter, err, tt.wantErr)
			}
			if err != nil {
				return
			}
			var text sql.NullString
			err = s.db.QueryRowContext(ctx, "SELECT json_extract(request_json,'$.text') FROM amux_thread_commands WHERE conversation_id=? AND id=? AND kind='prompt' AND state='queued'", task.ID, comment.ID).Scan(&text)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
			if got := err == nil; got != tt.wantPrompt || (got && !strings.Contains(text.String, "Please also update the docs")) {
				t.Errorf("comment prompt for the owner\n Recv: %#v %q\n Want %#v", got, text.String, tt.wantPrompt)
			}
		})
	}
}

func TestReopenTaskWithCommentReturnsADoneTaskToItsAgent(t *testing.T) {
	tests := []struct {
		name string
		// status is the task state before the comment.
		status     string
		owned      bool
		live       bool
		wantErr    error
		wantStatus string
		// wantReserved says the task is queued for the agent that finished it.
		wantReserved bool
	}{
		{name: "done task returns to its live agent", status: "done", owned: true, live: true, wantStatus: "todo", wantReserved: true},
		{name: "done task of an unreachable agent joins the automatic queue", status: "done", owned: true, wantStatus: "todo"},
		{name: "done task without an owner is refused", status: "done", wantErr: ErrTaskConflict, wantStatus: "done"},
		{name: "cancelled task is refused", status: "cancelled", owned: true, live: true, wantErr: ErrTaskConflict, wantStatus: "cancelled"},
		{name: "task in progress gets an ordinary comment", status: "in_progress", owned: true, live: true, wantStatus: "in_progress"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.Now()
			if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc'"); err != nil {
				t.Fatal(err)
			}
			owner, reviewer := *taskActor(), machineSession(7)
			seen := now
			if !tt.live {
				seen = now.Add(-5 * time.Minute)
			}
			registered, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{Origin: owner, Generation: owner.InstanceID}, seen)
			if err != nil {
				t.Fatal(err)
			}
			task := makeTask(t, s, nil)
			var encoded any
			if tt.owned {
				raw, _ := json.Marshal(owner)
				encoded = string(raw)
			}
			var done any
			if tt.status == "done" {
				done = now.UnixMilli()
			}
			if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status=?,owner_origin_json=?,done_at=? WHERE id=?", tt.status, encoded, done, task.ID); err != nil {
				t.Fatal(err)
			}
			comment, err := s.ReopenTaskWithComment(ctx, "tasks", task.ID, reviewer.SessionID, "agent", "The build fails; fix the import.", nil, &reviewer)
			if !errors.Is(err, tt.wantErr) || (err == nil && comment == nil) {
				t.Fatalf("ReopenTaskWithComment\n Recv: %#v, %v\n Want error %#v", comment, err, tt.wantErr)
			}
			detail, err := s.Task(ctx, "tasks", task.ID)
			if err != nil {
				t.Fatal(err)
			}
			var routing sessionTaskRouting
			_ = json.Unmarshal(detail.Task.Routing, &routing)
			reserved := detail.Task.OwnerOrigin != nil && *detail.Task.OwnerOrigin == owner && routing.Mode == "session" && routing.Target != nil && *routing.Target == registered.Target
			if detail.Task.Status != tt.wantStatus || (tt.wantStatus == "todo" && reserved != tt.wantReserved) || (tt.wantStatus == "todo" && !tt.wantReserved && (detail.Task.OwnerOrigin != nil || routing.Mode != "auto")) {
				t.Errorf("task after reopen\n Recv: status=%#v owner=%#v routing=%s\n Want status=%#v reserved=%#v", detail.Task.Status, detail.Task.OwnerOrigin, detail.Task.Routing, tt.wantStatus, tt.wantReserved)
			}
			if wantComments := map[bool]int{true: 0, false: 1}[tt.wantErr != nil]; len(detail.Comments) != wantComments {
				t.Errorf("comments after reopen\n Recv: %#v\n Want %#v", len(detail.Comments), wantComments)
			}
			if !tt.wantReserved {
				return
			}
			// The agent that finished the task adopts it and completes it again.
			assignment, err := s.AdoptWorkerTask(ctx, "tasks", task.ID, &owner, nil, "")
			if err != nil || assignment == nil || assignment.Task.Status != "in_progress" {
				t.Fatalf("adopt reopened task\n Recv: %#v, %v\n Want in_progress", assignment, err)
			}
			completed, err := s.CompleteTaskWork(ctx, "tasks", task.ID, strings.Repeat("a", 40), &owner)
			if err != nil || completed == nil || completed.Status != "done" {
				t.Errorf("complete reopened task\n Recv: %#v, %v\n Want done", completed, err)
			}
		})
	}
}
