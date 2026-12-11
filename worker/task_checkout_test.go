package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worktrees"
)

func TestNativeWorkerOpensPublishedTaskWorktree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, ctx, "github.com/example/native-pool", true, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	setupCheckoutOrigin(t, pool.Directory)
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "use a worktree", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.TransitionTask(ctx, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.AskTaskQuestion(ctx, pool.Project, task.ID, storage.CheckoutBlockQuestion("origin was temporarily unavailable"), nil, &slot.Owner); err != nil {
		t.Fatal(err)
	}
	conv, err := remote.CreateConversation(ctx, pool.Project, task.ID, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: conv.ID, Directory: pool.Directory, Owner: slot.Owner}
	if err = local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	opened := errors.New("provider fixture has opened")
	err = Run(ctx, Config{Store: local, Client: client, RunID: run.ID, Open: func(ctx context.Context, run storage.WorkerRun, _ conversation.Sink) (providers.Session, error) {
		if filepath.Base(run.Directory) != task.ID || !worktrees.New(run.Directory).IsManagedWorktree(ctx) {
			t.Fatalf("provider opened in the wrong directory: %s", run.Directory)
		}
		if lease, err := worktrees.New(run.Directory).LockCheckout(); err == nil {
			_ = lease.Close()
			t.Fatal("provider opened without its checkout lease")
		}
		binding, err := remote.TaskCheckoutBinding(ctx, pool.Project, task.ID)
		if err != nil || binding == nil || !binding.Published || binding.Branch != "amux/"+task.ID {
			t.Fatalf("provider started before its branch was published: %+v, %v", binding, err)
		}
		detail, err := remote.Task(ctx, pool.Project, task.ID)
		if err != nil || detail.Task.WaitingOnUser {
			t.Fatalf("provider started before the obsolete checkout question cleared: %+v, %v", detail, err)
		}
		return nil, opened
	}})
	if !errors.Is(err, opened) {
		t.Fatalf("provider did not open: %v", err)
	}
}

func TestDelegationInspectionDoesNotRequireSenderWorktree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, ctx, "github.com/example/native-pool", false, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := remote.InsertProject(ctx, storage.Project{Ident: "receiver", ChannelName: "receiver", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	parent, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Operations parent", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, parent.ID, storage.TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"), Policy: storage.TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	delegated, err := remote.DelegateTask(ctx, storage.TaskDelegationInput{
		SourceProject: pool.Project, TargetProject: "receiver", Title: "Inspect", Reporter: "test", ParentID: &parent.ID,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.UpdateTaskWorkflow(ctx, "receiver", delegated.TargetTask.ID, storage.TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"), Policy: storage.TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	id := delegated.SourceTask.ID
	if _, err := remote.TransitionTask(ctx, pool.Project, id, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	reason := "parent task " + parent.ID + " has no published checkout branch"
	if err := remote.SetTaskCheckoutBlock(ctx, pool.Project, id, slot.Owner, reason); err != nil {
		t.Fatal(err)
	}
	question, err := remote.AskTaskQuestion(ctx, pool.Project, id, storage.CheckoutBlockQuestion(reason), nil, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := remote.AnswerTaskQuestion(ctx, pool.Project, id, question.ID, "Inspect the completed delegation")
	if err != nil {
		t.Fatal(err)
	}
	if lease, err := reserveLargeCheckout(ctx, client, pool.Project, pool.Directory, id, slot.Owner); err != nil || lease != nil {
		t.Fatalf("inspection tried to reserve a checkout: lease=%v err=%v", lease, err)
	}
	run := storage.WorkerRun{Project: pool.Project, Owner: slot.Owner, Directory: pool.Directory}
	if lease, err := waitForTaskCheckout(ctx, client, &run, id, nil); err != nil || lease != nil || run.Directory != pool.Directory {
		t.Fatalf("inspection tried to provision a checkout: dir=%s lease=%v err=%v", run.Directory, lease, err)
	}
	source, err := client.TaskDetail(ctx, pool.Project, id)
	if err != nil || source.Task.WaitingOnUser || source.Task.CheckoutBlock != nil || source.Task.Status != "in_progress" {
		t.Fatalf("sender should be ready for inspection: %+v, %v", source, err)
	}
	foundAnswer := false
	for _, comment := range source.Comments {
		if comment.ID == answer.ID {
			foundAnswer = true
			break
		}
	}
	if !foundAnswer {
		t.Fatal("user answer is missing from the task available to the inspecting worker")
	}
	completed, err := remote.UpdateTaskWorkflow(ctx, pool.Project, id, storage.TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"),
	}, &slot.Owner)
	if err != nil || completed.Status != "done" {
		t.Fatalf("inspected sender could not complete: %+v, %v", completed, err)
	}
	target, err := client.Task(ctx, "receiver", delegated.TargetTask.ID)
	if err != nil || target.Status != "done" {
		t.Fatalf("inspection changed receiver completion: %+v, %v", target, err)
	}
}

func TestLargeCheckoutObservationAppliesToOtherHostAndTask(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, ctx, "github.com/example/native-pool", true, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	origin := t.TempDir()
	working := pool.Directory
	runGit(t, origin, "init", "--bare", "--initial-branch=main")
	runGit(t, working, "symbolic-ref", "HEAD", "refs/heads/main")
	runGit(t, working, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
	runGit(t, working, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "initial commit")
	runGit(t, working, "push", "origin", "main")
	small := filepath.Join(t.TempDir(), "second-host")
	runGit(t, filepath.Dir(small), "clone", origin, small)
	small, err := filepath.EvalSymlinks(small)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, small, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
	runGit(t, small, "remote", "set-url", "origin", "git@github.com:example/native-pool.git")
	prior, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "preexisting worktree", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.TransitionTask(ctx, pool.Project, prior.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	priorBinding := storage.TaskCheckoutBinding{
		Repository: "github.com/example/native-pool", Remote: "origin", DefaultBranch: "main",
		Branch: "amux/" + prior.ID, Prefix: "amux/", Published: true,
	}
	if _, err := remote.BindTaskCheckout(ctx, pool.Project, prior.ID, priorBinding, &slot.Owner); err != nil {
		t.Fatal(err)
	}
	lfs := t.TempDir()
	runGit(t, working, "config", "lfs.storage", lfs)
	object, err := os.Create(filepath.Join(lfs, "git-lfs-data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := object.Truncate(worktrees.DefaultMaxRepositoryBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := object.Close(); err != nil {
		t.Fatal(err)
	}

	first, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "first host", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	firstLease, err := reserveLargeCheckout(ctx, client, pool.Project, working, first.ID, slot.Owner)
	if err != nil || firstLease == nil {
		t.Fatalf("large host did not reserve its default checkout: %v, %v", firstLease, err)
	}
	defer firstLease.Close()
	second, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "second host", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if secondLease, err := reserveLargeCheckout(ctx, client, pool.Project, working, second.ID, slot.Owner); err == nil || secondLease != nil {
		t.Fatalf("second task obtained the busy checkout: %v, %v", secondLease, err)
	}
	if above, err := worktrees.New(small).RepositoryExceedsLimit(ctx, worktrees.DefaultMaxRepositoryBytes); err != nil || above {
		t.Fatalf("second host fixture is not a small clone: %v, %v", above, err)
	}
	secondLease, err := reserveLargeCheckout(ctx, client, pool.Project, small, second.ID, slot.Owner)
	if err != nil || secondLease == nil {
		t.Fatalf("small host did not obey the project policy: %v, %v", secondLease, err)
	}
	defer secondLease.Close()
	if _, err := remote.TransitionTask(ctx, pool.Project, second.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	project, err := checkoutProject(ctx, client, pool.Project)
	if err != nil || project == nil {
		t.Fatalf("second host could not load the project policy: %v, %v", project, err)
	}
	run := storage.WorkerRun{Project: pool.Project, Directory: small, Owner: slot.Owner}
	task, err := client.Task(ctx, pool.Project, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := provisionTaskCheckout(ctx, client, &run, project, task, secondLease)
	if err != nil || lease != nil || !run.LargeRepository || run.Directory != small {
		t.Fatalf("second host did not provision on default: run=%+v lease=%v err=%v", run, lease, err)
	}
	binding, err := remote.TaskCheckoutBinding(ctx, pool.Project, second.ID)
	if err != nil || binding == nil || !binding.LargeRepository || binding.Branch != "main" || !binding.Published {
		t.Fatalf("second task has the wrong branch binding: %+v, %v", binding, err)
	}
	priorTask, err := client.Task(ctx, pool.Project, prior.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provisionTaskCheckout(ctx, client, &run, project, priorTask, nil); err == nil || !strings.Contains(err.Error(), priorBinding.Branch) {
		t.Fatalf("existing small binding did not report that its branch needs resolution: %v", err)
	}
	recorded, err := remote.TaskCheckoutBinding(ctx, pool.Project, prior.ID)
	priorBinding.BaseBranch, priorBinding.IntegrationTarget = "main", "main"
	if err != nil || recorded == nil || *recorded != priorBinding {
		t.Fatalf("large repository policy changed an existing branch binding: %+v, %v", recorded, err)
	}
}

func setupCheckoutOrigin(t *testing.T, directory string) {
	t.Helper()
	origin := t.TempDir()
	runGit(t, origin, "init", "--bare", "--initial-branch=main")
	runGit(t, directory, "symbolic-ref", "HEAD", "refs/heads/main")
	runGit(t, directory, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
	runGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "initial commit")
	runGit(t, directory, "push", "origin", "main")
}

type checkoutTestTransport func(*http.Request) (*http.Response, error)

func (f checkoutTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMissingCheckoutEvidenceRecordsBlockWithoutQuestion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	attempt, stop := context.WithCancel(ctx)
	defer stop()
	bindingStatus := 0
	transport := checkoutTestTransport(func(r *http.Request) (*http.Response, error) {
		// The next task read starts the retry, after the worker's question decision.
		if bindingStatus != 0 && r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/tasks/") {
			stop()
			return nil, context.Canceled
		}
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err == nil && r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/checkout-binding") {
			bindingStatus = resp.StatusCode
		}
		return resp, err
	})
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, ctx, "github.com/example/native-pool", true, transport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	setupCheckoutOrigin(t, pool.Directory)
	parent, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Completed software work", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, parent.ID, storage.TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage(`["main.go"]`), Policy: storage.TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	child, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Follow up", ParentID: &parent.ID, Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.TransitionTask(ctx, pool.Project, child.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{Project: pool.Project, Owner: slot.Owner, Directory: pool.Directory}
	if _, err := waitForTaskCheckout(attempt, client, &run, child.ID, nil); !errors.Is(err, context.Canceled) || bindingStatus != http.StatusUnprocessableEntity {
		t.Fatalf("expected retry after missing checkout evidence, got binding status %d and error %v", bindingStatus, err)
	}
	detail, err := remote.Task(ctx, pool.Project, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := storage.ErrTaskCheckoutEvidence.Error() + ": completed software parent task " + parent.ID + " has no verifiable published submission"
	if block := detail.Task.CheckoutBlock; block == nil || *block != want {
		t.Fatalf("expected missing evidence block %q, got task %+v", want, detail.Task)
	}
	questions, err := remote.OpenTaskQuestions(ctx, pool.Project)
	if err != nil || len(questions) != 0 || detail.Task.WaitingOnUser {
		t.Fatalf("missing evidence prompted the user: waiting=%v questions=%+v err=%v", detail.Task.WaitingOnUser, questions, err)
	}
}
