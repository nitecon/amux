package client

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

const project = "scheduler"

var schedulingBinary = flag.String("amux-test-binary", "", "Exercise scheduling against this built gateway executable")

func schedulingGateway(t *testing.T) (*storage.Store, *Client) {
	ctx := t.Context()
	dir := t.TempDir()
	database := filepath.Join(dir, "gateway.db")
	store, err := storage.Open(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: "internal", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	if *schedulingBinary != "" {
		configuration := filepath.Join(dir, "server.yaml")
		if err := os.WriteFile(configuration, []byte(fmt.Sprintf("database: %s\nlisten: 127.0.0.1:0\napi-key-env: AMUX_TEST_KEY\n", database)), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, *schedulingBinary, "server", "--config", configuration)
		cmd.Env = append(os.Environ(), "HOME="+dir, "AMUX_TEST_KEY=fixture")
		cmd.Stderr = os.Stderr
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Signal(os.Interrupt); cmd.Wait() })
		reader := bufio.NewReader(out)
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		address, ok := strings.CutPrefix(strings.TrimSpace(line), "listening ")
		if !ok {
			t.Fatalf("unexpected startup output %q", line)
		}
		go io.Copy(io.Discard, reader)
		client, err := New("http://"+address, "fixture", nil)
		if err != nil {
			t.Fatal(err)
		}
		return store, client
	}
	handler, err := gateway.NewHandler(store, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	remote := httptest.NewServer(handler)
	t.Cleanup(remote.Close)
	client, err := New(remote.URL, "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	return store, client
}

func TestIdleOwnerWithOpenQuestionCanReceiveWork(t *testing.T) {
	ctx := t.Context()
	store, client := schedulingGateway(t)
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	newTask := func(title string) *storage.Task {
		t.Helper()
		task, err := store.InsertTask(ctx, storage.TaskInsert{Project: project, Title: title, Reporter: "user"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	waiting := newTask("Await a user decision")
	if _, err := store.TransitionTask(ctx, project, waiting.ID, "in_progress", &owner); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AskTaskQuestion(ctx, project, waiting.ID, "Which input?", nil, &owner); err != nil {
		t.Fatal(err)
	}
	queued := newTask("Independent work")
	now := time.Now()
	last := now.Add(-time.Hour).UnixMilli()
	report := storage.PresenceAgent{ProjectIdent: project, Origin: owner, ExecutionIdle: true, AutoAssign: true, LastActivityAt: &last}
	if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: owner.SessionID, Sequence: 1, Agents: []storage.PresenceAgent{report}}); err != nil {
		t.Fatal(err)
	}
	if err := store.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, task := range []*storage.Task{waiting, queued} {
		got, err := store.Task(ctx, project, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Task.OwnerOrigin == nil || *got.Task.OwnerOrigin != owner || got.Task.WaitingOnUser != (task == waiting) {
			t.Fatalf("%s: owner=%v waiting=%v", task.Title, got.Task.OwnerOrigin, got.Task.WaitingOnUser)
		}
	}
}

func TestReviewFallbackRequiresSoleSessionAndFreshContext(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		clear, peer, allowed bool
	}{
		{"sole fresh session", true, false, true},
		{"sole session retaining context", false, false, false},
		{"busy peer remains online", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store, client := schedulingGateway(t)
			owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "linux"}
			task, err := store.InsertTask(ctx, storage.TaskInsert{Project: project, Title: "Review", Reporter: "fixture", Labels: []string{"task-review", "review-provider:codex", "review-exclude:" + owner.SessionID}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			agents := []storage.PresenceAgent{{ProjectIdent: project, Origin: owner, AutoAssign: true, ExecutionIdle: true, ReviewContextClear: tc.clear}}
			if tc.peer {
				peer := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
				agents = append(agents, storage.PresenceAgent{ProjectIdent: project, Origin: peer, Busy: true})
			}
			if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: owner.SessionID, Sequence: 1, Agents: agents}); err != nil {
				t.Fatal(err)
			}
			_, err = client.TaskUpdate(ctx, project, task.ID, storage.TaskWorkflowUpdate{Status: "in_progress"}, &owner, nil)
			if (err == nil) != tc.allowed {
				t.Fatalf("claim allowed=%v, want %v: %v", err == nil, tc.allowed, err)
			}
		})
	}
}

func TestMissingFinishedSubmissionParksReview(t *testing.T) {
	ctx := t.Context()
	store, client := schedulingGateway(t)
	parent, err := store.InsertTask(ctx, storage.TaskInsert{Project: project, Title: "Source", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.TaskUpdate(ctx, project, parent.ID, storage.TaskWorkflowUpdate{Status: "done"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: project, Title: "Review", Reporter: "user", ParentID: &parent.ID, Labels: []string{"task-review"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	if _, err := client.TaskUpdate(ctx, project, task.ID, storage.TaskWorkflowUpdate{Status: "in_progress"}, &owner, nil); err != nil {
		t.Fatal(err)
	}
	binding := storage.TaskCheckoutBinding{Repository: "github.com/example/scheduler", Remote: "origin", DefaultBranch: "main", Prefix: "amux/", Branch: "amux/" + task.ID}
	if _, err := client.BindTaskCheckout(ctx, project, task.ID, binding, owner); err == nil {
		t.Fatal("checkout succeeded without evidence")
	}
	result, err := client.Task(ctx, project, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "user_review" || result.OwnerOrigin != nil || result.ReviewAction == nil {
		t.Fatalf("status=%s owner=%v action=%v", result.Status, result.OwnerOrigin, result.ReviewAction)
	}
}

func TestClaudeSubmissionAssignedToIndependentCodex(t *testing.T) {
	ctx := t.Context()
	store, client := schedulingGateway(t)
	author := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "linux"}
	reviewer := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	source, err := store.InsertTask(ctx, storage.TaskInsert{Project: project, Title: "Implementation", Reporter: "fixture"}, &author)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.TaskUpdate(ctx, project, source.ID, storage.TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage(`["main.go"]`)}, &author, nil); err != nil {
		t.Fatal(err)
	}
	var reviews []storage.Task
	deadline := time.Now().Add(5 * time.Second)
	for {
		reviews, err = store.TaskReviewChildren(ctx, project, source.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(reviews) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("completed submission produced no reviews")
		}
		time.Sleep(10 * time.Millisecond)
	}
	last := time.Now().Add(-time.Minute).UnixMilli()
	presence := []storage.PresenceAgent{{ProjectIdent: project, Origin: author, AutoAssign: true, ReviewContextClear: true, LastActivityAt: &last}, {ProjectIdent: project, Origin: reviewer, AutoAssign: true, Busy: true, ReviewContextClear: true, LastActivityAt: &last}}
	for i := range 2 {
		presence[1].Busy = i == 0
		if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: "fixture", Sequence: int64(i + 1), Agents: presence}); err != nil {
			t.Fatal(err)
		}
		if err := store.ReconcileAssignments(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		assigned := 0
		for _, review := range reviews {
			current, err := client.Task(ctx, project, review.ID)
			if err != nil {
				t.Fatal(err)
			}
			if current.OwnerOrigin != nil {
				assigned++
				if *current.OwnerOrigin != reviewer {
					t.Fatalf("wrong reviewer %v", current.OwnerOrigin)
				}
			}
		}
		if assigned != i {
			t.Fatalf("busy=%t: assigned %d reviews, want %d", presence[1].Busy, assigned, i)
		}
	}
}

func TestActiveFallbackReviewerCanResume(t *testing.T) {
	ctx := t.Context()
	store, client := schedulingGateway(t)
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "linux"}
	target, err := client.RegisterTarget(ctx, project, storage.TargetRegistration{Origin: owner, Generation: owner.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: project, Title: "Review", Reporter: "fixture", Labels: []string{"task-review", "review-provider:codex", "review-exclude:" + owner.SessionID}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	report := storage.PresenceReport{Source: owner.SessionID, Sequence: 1, Agents: []storage.PresenceAgent{{ProjectIdent: project, Origin: owner, ReviewContextClear: true}}}
	if _, err := client.ReportPresence(ctx, report); err != nil {
		t.Fatal(err)
	}
	if _, err := client.TaskUpdate(ctx, project, task.ID, storage.TaskWorkflowUpdate{Status: "in_progress"}, &owner, nil); err != nil {
		t.Fatal(err)
	}
	thread, err := client.CreateConversation(ctx, project, task.ID, owner)
	if err != nil {
		t.Fatal(err)
	}
	report.Sequence++
	report.Agents[0].Busy = true
	report.Agents[0].ReviewContextClear = false
	if _, err := client.ReportPresence(ctx, report); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AssignTaskFromUser(ctx, project, task.ID, target.Target, time.Now()); err != nil {
		t.Errorf("reselecting active reviewer: %v", err)
	}
	next := owner
	next.InstanceID = uuid.NewString()
	run := storage.WorkerRun{Project: project, ConversationID: thread.ID, Owner: owner, ThreadGeneration: thread.Generation}
	if err := client.Resume(ctx, run, next); err != nil {
		t.Fatal(err)
	}
	got, err := client.Task(ctx, project, task.ID)
	if err != nil || got.OwnerOrigin == nil || *got.OwnerOrigin != next || got.Status != "in_progress" {
		t.Fatalf("resumed review: %+v, %v", got, err)
	}
}
