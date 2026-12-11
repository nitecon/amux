package worker

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worksubmission"
)

func TestCompletedParentFollowupChecksOutSubmitsAndMerges(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	store, local, client, gateway, pool, slot := poolRegistrationFixture(t, ctx, "github.com/example/native-pool", true, http.DefaultTransport)
	defer store.Close()
	defer local.Close()
	defer gateway.Close()
	defer gateway.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(ctx)
	if err := store.SetPluginEnabled(ctx, "review", false); err != nil {
		t.Fatal(err)
	}
	origin := t.TempDir()
	root := pool.Directory
	runGit(t, origin, "init", "--bare", "--initial-branch=main")
	runGit(t, root, "symbolic-ref", "HEAD", "refs/heads/main")
	runGit(t, root, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
	runGit(t, root, "config", "user.name", "Fixture")
	runGit(t, root, "config", "user.email", "fixture@example.test")
	runGit(t, root, "commit", "--allow-empty", "-m", "Initial")
	runGit(t, root, "push", "-u", "origin", "main")
	parent, err := store.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Landed parent", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, pool.Project, parent.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	child, err := store.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Follow up", Reporter: "fixture", ParentID: &parent.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	child, err = store.TransitionTask(ctx, pool.Project, child.ID, "in_progress", &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{Project: pool.Project, Directory: root, Owner: slot.Owner}
	project, err := checkoutProject(ctx, client, pool.Project)
	if err != nil || project == nil {
		t.Fatalf("read checkout project: %+v %v", project, err)
	}
	if lease, err := provisionTaskCheckout(ctx, client, &run, project, child, nil, false); !errors.Is(err, storage.ErrTaskCheckoutPrerequisite) {
		if lease != nil {
			_ = lease.Close()
		}
		t.Fatalf("unpublished parent must reach the worker as a checkout prerequisite: %v", err)
	}
	parentBranch := "amux/" + parent.ID
	runGit(t, root, "checkout", "-b", parentBranch)
	runGit(t, root, "commit", "--allow-empty", "-m", "Parent work")
	runGit(t, root, "push", "origin", parentBranch)
	runGit(t, root, "checkout", "main")
	runGit(t, root, "merge", "--ff-only", parentBranch)
	runGit(t, root, "push", "origin", "main")
	head := func(dir, ref string) string {
		t.Helper()
		output, err := exec.Command("git", "-C", dir, "rev-parse", "--verify", ref).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(output))
	}
	landed := head(root, "HEAD")
	if _, err := store.AddTaskComment(ctx, pool.Project, parent.ID, "fixture", "agent", "Work submitted: "+landed+"\n\nFiles:\n- parent.txt", nil, &slot.Owner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskWorkflow(ctx, pool.Project, parent.ID, storage.TaskWorkflowUpdate{Status: "done", Policy: storage.TaskTransitionPolicy{HumanRequest: true}}, nil); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "push", "origin", "--delete", parentBranch)
	runGit(t, root, "branch", "-d", parentBranch)
	runGit(t, root, "commit", "--allow-empty", "-m", "Later upstream change")
	runGit(t, root, "push", "origin", "main")
	latest := head(root, "HEAD")
	dirty := filepath.Join(root, "other-owner.txt")
	if err := os.WriteFile(dirty, []byte("unpublished"), 0600); err != nil {
		t.Fatal(err)
	}
	reason := "parent task " + parent.ID + " has no published checkout branch"
	if err := client.SetTaskCheckoutBlock(ctx, pool.Project, child.ID, slot.Owner, reason); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AskTaskQuestion(ctx, pool.Project, child.ID, storage.CheckoutBlockQuestion(reason), nil, &slot.Owner); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer func() { cancel() }()
	lease, err := waitForTaskCheckout(ctx, client, &run, child.ID, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	questions, err := client.OpenTaskQuestions(ctx)
	if err != nil || len(questions) != 0 {
		t.Fatalf("recovered checkout still has open questions: %+v %v", questions, err)
	}
	if filepath.Base(run.Directory) != child.ID || head(run.Directory, "HEAD") != latest {
		t.Fatal("worker did not start the follow-up in its own checkout of the landed work")
	}
	t.Run("fresh host uses the recorded branch and target", func(t *testing.T) {
		otherHome := t.TempDir()
		t.Setenv("HOME", otherHome)
		t.Setenv("USERPROFILE", otherHome)
		clone := filepath.Join(otherHome, "project")
		runGit(t, otherHome, "clone", origin, clone)
		runGit(t, clone, "remote", "set-url", "origin", "git@github.com:example/native-pool.git")
		runGit(t, clone, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
		phaseCtx, phaseCancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer phaseCancel()
		second := storage.WorkerRun{Project: pool.Project, Directory: clone, Owner: slot.Owner}
		secondLease, err := waitForTaskCheckout(phaseCtx, client, &second, child.ID, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		defer secondLease.Close()
		binding, err := client.TaskCheckoutBinding(phaseCtx, pool.Project, child.ID)
		if err != nil || binding == nil || binding.BaseBranch != "main" || binding.IntegrationTarget != "main" ||
			binding.RequiredCommit != landed || binding.Branch != "amux/"+child.ID {
			t.Fatalf("unexpected recovered binding: %+v, %v", binding, err)
		}
		if second.Directory == run.Directory || head(second.Directory, "HEAD") != latest {
			t.Fatal("fresh checkout did not reopen the published task branch")
		}
	})
	cancel()
	ctx, cancel = context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := os.WriteFile(filepath.Join(run.Directory, "followup.txt"), []byte("follow-up\n"), 0600); err != nil {
		t.Fatal(err)
	}
	input := worksubmission.Input{Project: pool.Project, TaskID: child.ID, Root: run.Directory, Origin: &slot.Owner, Message: "Complete follow-up", Paths: []string{"followup.txt"}}
	submission, err := worksubmission.SubmitTask(ctx, client, input, "")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	ctx, cancel = context.WithTimeout(t.Context(), 30*time.Second)
	if _, err := client.TaskUpdate(ctx, pool.Project, child.ID, storage.TaskWorkflowUpdate{Status: "done"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, pool.Project, child.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	input.Paths, input.Message, input.Integrate = nil, "", true
	if _, err := worksubmission.SubmitTask(ctx, client, input, ""); err != nil {
		t.Fatal(err)
	}
	if head(origin, "refs/heads/main") != submission.Reference || head(root, "HEAD") != latest {
		t.Fatal("integration did not advance the remote independently of the shared checkout")
	}
	if data, err := os.ReadFile(dirty); err != nil || string(data) != "unpublished" {
		t.Fatalf("shared checkout changes were disturbed: %q %v", data, err)
	}
	cancel()
	ctx, cancel = context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// A historical review of the same parent must see the submitted revision,
	// even after both the unrelated upstream change and the follow-up landed.
	review, err := store.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Review landed work", Reporter: "fixture", ParentID: &parent.ID, Labels: []string{"task-review"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reviewer := slot.Owner
	reviewer.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	reviewer.InstanceID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	if _, err := store.TransitionTask(ctx, pool.Project, review.ID, "in_progress", &reviewer); err != nil {
		t.Fatal(err)
	}
	reviewRun := storage.WorkerRun{Project: pool.Project, Directory: root, Owner: reviewer}
	reviewLease, err := waitForTaskCheckout(ctx, client, &reviewRun, review.ID, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reviewLease.Close()
	if got := head(reviewRun.Directory, "HEAD"); got != landed {
		t.Fatalf("review started at %s, want exact parent submission %s", got, landed)
	}
	if err := worksubmission.VerifyTaskReview(ctx, client, pool.Project, review.ID, reviewRun.Directory); err != nil {
		t.Fatal(err)
	}
	runGit(t, reviewRun.Directory, "commit", "--allow-empty", "-m", "Wrong review revision")
	if err := worksubmission.VerifyTaskReview(ctx, client, pool.Project, review.ID, reviewRun.Directory); err == nil {
		t.Fatal("accepted a different commit for the historical review")
	}
}
