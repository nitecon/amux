package submission

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestSubmitTaskAfterFastForwardToIntegrationTarget(t *testing.T) {
	isolateIntegrationGit(t)
	f := newFixture(t)
	store, client, repository, _ := integrationGateway(t, f)
	origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	task, err := store.InsertTask(t.Context(), storage.TaskInsert{Project: "demo", Title: "Updated base", Reporter: "test"}, &origin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(t.Context(), "demo", task.ID, "in_progress", &origin); err != nil {
		t.Fatal(err)
	}
	branch := "amux/" + task.ID
	f.git(t, f.root, "branch", branch)
	f.git(t, f.root, "push", "origin", branch)
	write(t, filepath.Join(f.root, "upstream.txt"), "current main\n")
	f.git(t, f.root, "add", "upstream.txt")
	f.git(t, f.root, "commit", "-m", "Advance main")
	f.git(t, f.root, "push", "origin", "main")
	target := f.head(t)
	f.git(t, f.root, "checkout", branch)
	f.git(t, f.root, "branch", "--set-upstream-to=origin/"+branch)
	f.git(t, f.root, "merge", "--ff-only", "origin/main")
	binding := storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true}
	if _, err := client.BindTaskCheckout(t.Context(), "demo", task.ID, binding, origin); err != nil {
		t.Fatal(err)
	}
	// Reproduce the old preflight failure on this otherwise valid base.
	r := &repo{root: f.root}
	if err := r.verifyPublished(t.Context(), "origin", branch, target, true); err == nil {
		t.Fatal("old preflight unexpectedly accepted updated HEAD")
	}
	write(t, filepath.Join(f.root, "task.txt"), "task change\n")
	write(t, filepath.Join(f.root, "unrelated.txt"), "preserve\n")
	receipt, err := SubmitTask(t.Context(), client, Input{Project: "demo", TaskID: task.ID, Root: f.root, Message: "Submit on current main", Paths: []string{"task.txt"}, Origin: &origin}, "")
	if err != nil {
		t.Fatal(err)
	}
	if parent := f.git(t, f.root, "rev-parse", receipt.Reference+"^"); parent != target {
		t.Fatalf("parent=%s target=%s", parent, target)
	}
	if tip := f.git(t, f.remote, "rev-parse", "refs/heads/"+branch); tip != receipt.Reference {
		t.Fatalf("published=%s receipt=%+v", tip, receipt)
	}
	if f.remoteHead(t) != target {
		t.Fatal("submission changed main")
	}
	if status := f.git(t, f.root, "status", "--porcelain"); status != "?? unrelated.txt" {
		t.Fatalf("unrelated work: %s", status)
	}
	saved, err := client.Task(t.Context(), "demo", task.ID)
	if err != nil || saved.Submission == nil || saved.Submission.Commit != receipt.Reference {
		t.Fatalf("task=%+v err=%v", saved, err)
	}
}

func TestSubmissionBaseRejectsUnpublishedHistoryAndMovedTaskTip(t *testing.T) {
	for _, scenario := range []string{"local commit", "moved task tip", "target missing task history", "stale target"} {
		t.Run(scenario, func(t *testing.T) {
			isolateIntegrationGit(t)
			f := newFixture(t)
			branch := "amux/" + taskID()
			f.git(t, f.root, "checkout", "-b", branch)
			f.git(t, f.root, "push", "-u", "origin", branch)
			expected := f.head(t)
			write(t, filepath.Join(f.root, "next.txt"), "next\n")
			f.git(t, f.root, "add", "next.txt")
			f.git(t, f.root, "commit", "-m", "Next")
			head := f.head(t)
			switch scenario {
			case "moved task tip":
				// Change the bare remote without updating local tracking refs.
				f.git(t, f.remote, "fetch", f.root, head)
				f.git(t, f.remote, "update-ref", "refs/heads/"+branch, head)
			case "target missing task history":
				f.git(t, f.remote, "fetch", f.root, head)
				f.git(t, f.remote, "update-ref", "refs/heads/"+branch, head)
				f.git(t, f.root, "fetch", "origin")
				f.git(t, f.root, "reset", "--hard", expected)
			case "stale target":
				f.git(t, f.root, "push", "origin", "HEAD:main")
				// HEAD beyond task but behind main.
				write(t, filepath.Join(f.root, "later.txt"), "later\n")
				f.git(t, f.root, "add", "later.txt")
				f.git(t, f.root, "commit", "-m", "Later main")
				f.git(t, f.root, "push", "origin", "HEAD:main")
				f.git(t, f.root, "reset", "--hard", head)
			}
			r := &repo{root: f.root}
			_, _, err := r.verifySubmissionBase(t.Context(), &storage.TaskCheckoutBinding{Remote: "origin", Branch: branch, IntegrationTarget: "main"}, nil)
			if err == nil {
				t.Fatal("accepted unsafe submission base")
			}
		})
	}
}

func TestSubmissionLeaseRejectsConcurrentContainedAdvance(t *testing.T) {
	isolateIntegrationGit(t)
	f := newFixture(t)
	expected := f.head(t)
	write(t, filepath.Join(f.root, "main.txt"), "main\n")
	f.git(t, f.root, "add", "main.txt")
	f.git(t, f.root, "commit", "-m", "Concurrent advance")
	moved := f.head(t)
	// Remote moves to an ancestor of our eventual commit, a race that a plain
	// fast-forward push would accept despite the expected-tip check.
	f.git(t, f.remote, "fetch", f.root, moved)
	f.git(t, f.remote, "update-ref", "refs/heads/main", moved)
	write(t, filepath.Join(f.root, "task.txt"), "task\n")
	_, err := Submit(t.Context(), Request{Root: f.root, TaskID: taskID(), Message: "Task", Paths: []string{"task.txt"}, NoRebase: true, ExpectedRemoteCommit: expected}, DefaultPreferences(), nil)
	if err == nil || !strings.Contains(err.Error(), "kept locally and was not pushed") {
		t.Fatalf("error=%v", err)
	}
	if f.remoteHead(t) != moved {
		t.Fatal("concurrent remote tip changed")
	}
}

func TestResumeSubmissionAfterFastForwardToIntegrationTarget(t *testing.T) {
	for _, valid := range []bool{true, false} {
		t.Run(map[bool]string{true: "published target", false: "local history"}[valid], func(t *testing.T) {
			isolateIntegrationGit(t)
			f := newFixture(t)
			expected := f.head(t)
			branch := "amux/" + taskID()
			f.git(t, f.root, "branch", branch)
			f.git(t, f.root, "push", "origin", branch)
			write(t, filepath.Join(f.root, "upstream.txt"), "main\n")
			f.git(t, f.root, "add", "upstream.txt")
			f.git(t, f.root, "commit", "-m", "Advance main")
			if valid {
				f.git(t, f.root, "push", "origin", "main")
			}
			f.git(t, f.root, "checkout", branch)
			f.git(t, f.root, "branch", "--set-upstream-to=origin/"+branch)
			f.git(t, f.root, "merge", "--ff-only", "main")
			// Reject publication after committing, leaving the real recovery state.
			hook := filepath.Join(f.remote, "hooks", "pre-receive")
			write(t, hook, "#!/bin/sh\nexit 1\n")
			if err := os.Chmod(hook, 0755); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(f.root, "task.txt"), "task\n")
			req := Request{Root: f.root, TaskID: taskID(), Message: "Task", Paths: []string{"task.txt"}, NoRebase: true, ExpectedRemoteCommit: expected, IntegrationTarget: "main"}
			if _, err := Submit(t.Context(), req, DefaultPreferences(), nil); err == nil {
				t.Fatal("expected rejected push")
			}
			commit := f.head(t)
			if err := os.Remove(hook); err != nil {
				t.Fatal(err)
			}
			req.ExpectedRemoteCommit = ""
			outcome, err := Resume(t.Context(), req, DefaultPreferences(), commit, nil)
			if !valid {
				if err == nil {
					t.Fatal("resumed unpublished history")
				}
				return
			}
			if err != nil || outcome.Reference != commit {
				t.Fatalf("resume=%+v err=%v", outcome, err)
			}
			if tip := f.git(t, f.remote, "rev-parse", "refs/heads/"+branch); tip != commit {
				t.Fatalf("published=%s want=%s", tip, commit)
			}
			if _, err := Resume(t.Context(), req, DefaultPreferences(), commit, nil); err != nil {
				t.Fatalf("idempotent resume: %v", err)
			}
		})
	}
}

// A review or integration evaluation starts on a branch origin does not have
// yet. Its first submission creates that branch at the new commit.
func TestSubmitTaskCreatesUnpublishedBranchOnFirstCommit(t *testing.T) {
	isolateIntegrationGit(t)
	f := newFixture(t)
	store, client, repository, _ := integrationGateway(t, f)
	origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	base := f.head(t)
	start := func(labels ...string) (string, Input) {
		t.Helper()
		task, err := store.InsertTask(t.Context(), storage.TaskInsert{Project: "demo", Title: "Checkout", Reporter: "test", Labels: labels}, &origin)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.TransitionTask(t.Context(), "demo", task.ID, "in_progress", &origin); err != nil {
			t.Fatal(err)
		}
		branch := "amux/" + task.ID
		f.git(t, f.root, "checkout", "-B", branch, base)
		f.git(t, f.root, "config", "branch."+branch+".remote", "origin")
		f.git(t, f.root, "config", "branch."+branch+".merge", "refs/heads/"+branch)
		binding := storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true}
		if _, err := client.BindTaskCheckout(t.Context(), "demo", task.ID, binding, origin); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(f.root, "task.txt"), "correction\n")
		return branch, Input{Project: "demo", TaskID: task.ID, Root: f.root, Message: "Correct the integration", Paths: []string{"task.txt"}, Origin: &origin}
	}
	unpublished := func(branch string) {
		t.Helper()
		if tip := f.git(t, f.remote, "for-each-ref", "refs/heads/"+branch); tip != "" {
			t.Fatalf("rejected submission published %q", tip)
		}
	}
	// An ordinary task whose published branch was deleted and pruned may not
	// recreate it from the base branch.
	branch, input := start()
	if _, err := SubmitTask(t.Context(), client, input, ""); err == nil {
		t.Fatal("ordinary task recreated its missing branch")
	}
	unpublished(branch)

	branch, input = start("task-review")
	// History known only through a stale tracking ref may not start the branch,
	// whether the submission commits it or resumes a commit made on top of it.
	f.git(t, f.root, "commit", "--allow-empty", "-m", "Local only")
	f.git(t, f.root, "update-ref", "refs/remotes/origin/stale", "HEAD")
	if _, err := SubmitTask(t.Context(), client, input, ""); err == nil {
		t.Fatal("unpublished local history started the task branch")
	}
	f.git(t, f.root, "add", "task.txt")
	f.git(t, f.root, "commit", "-m", "Correct the integration\n\nAmuxID: "+input.TaskID)
	resume := input
	resume.Message, resume.ResumeCommit = "", f.head(t)
	if _, err := SubmitTask(t.Context(), client, resume, ""); err == nil {
		t.Fatal("resume published history from a stale tracking ref")
	}
	unpublished(branch)
	f.git(t, f.root, "reset", base)
	// A rejected first push leaves the commit local; resuming publishes it.
	hook := filepath.Join(f.remote, "hooks", "pre-receive")
	write(t, hook, "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(hook, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := SubmitTask(t.Context(), client, input, ""); err == nil || !strings.Contains(err.Error(), "kept locally and was not pushed") {
		t.Fatalf("rejected push error=%v", err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	commit := f.head(t)
	// A branch another writer creates between the absence check and the push
	// is not fast-forwarded.
	f.git(t, f.remote, "update-ref", "refs/heads/"+branch, base)
	resume.ResumeCommit = commit
	r := &repo{root: f.root}
	if _, err := r.publishSubmission(t.Context(), upstream{"origin", "refs/heads/" + branch}, commit, input.TaskID, nil, true, "", true); err == nil {
		t.Fatal("first publication advanced a branch another writer created")
	}
	if tip := f.git(t, f.remote, "rev-parse", "refs/heads/"+branch); tip != base {
		t.Fatalf("concurrently created branch moved to %s", tip)
	}
	f.git(t, f.remote, "update-ref", "-d", "refs/heads/"+branch)
	receipt, err := SubmitTask(t.Context(), client, resume, "")
	if err != nil {
		t.Fatal(err)
	}
	if parent := f.git(t, f.root, "rev-parse", receipt.Reference+"^"); parent != base || receipt.Reference != commit {
		t.Fatalf("parent=%s base=%s receipt=%+v", parent, base, receipt)
	}
	if tip := f.git(t, f.remote, "rev-parse", "refs/heads/"+branch); tip != receipt.Reference {
		t.Fatalf("published=%s receipt=%+v", tip, receipt)
	}
	saved, err := client.Task(t.Context(), "demo", input.TaskID)
	if err != nil || saved.Submission == nil || saved.Submission.Commit != receipt.Reference {
		t.Fatalf("task=%+v err=%v", saved, err)
	}
}
