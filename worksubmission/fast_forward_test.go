package worksubmission

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
)

func TestSubmitWorkPublishesTargetFastForwardAndRejectsOtherHistory(t *testing.T) {
	for _, history := range []string{"fast-forward", "target merge", "remote ahead", "divergent remote", "local commit"} {
		t.Run(history, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			store, client, repository, _ := integrationGateway(t, f)
			author := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
			task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Test fast-forward", Reporter: "test"}, &author)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.TransitionTask(ctx, "demo", task.ID, "in_progress", &author); err != nil {
				t.Fatal(err)
			}
			branch := "amux/" + task.ID
			f.git(t, f.root, "checkout", "-b", branch)
			if history == "target merge" {
				f.git(t, f.root, "commit", "--allow-empty", "-m", "Published task work")
			}
			f.git(t, f.root, "push", "-u", "origin", branch)
			published := f.head(t)
			if _, err := store.BindTaskCheckout(ctx, "demo", task.ID, storage.TaskCheckoutBinding{
				Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true,
			}, &author); err != nil {
				t.Fatal(err)
			}
			// The target moves after the task branch was published.
			f.git(t, f.root, "checkout", "main")
			write(t, filepath.Join(f.root, "upstream.txt"), "upstream\n")
			f.git(t, f.root, "add", "upstream.txt")
			f.git(t, f.root, "commit", "-m", "Upstream work")
			f.git(t, f.root, "push")
			f.git(t, f.root, "checkout", branch)
			rejected := ""
			switch history {
			case "fast-forward":
				f.git(t, f.root, "merge", "--ff-only", "origin/main")
			case "target merge":
				f.git(t, f.root, "merge", "--no-edit", "origin/main")
			case "remote ahead":
				f.git(t, f.root, "push", "origin", "origin/main:refs/heads/"+branch)
				rejected = "fast-forward this checkout"
			case "divergent remote":
				f.git(t, f.root, "merge", "--ff-only", "origin/main")
				f.git(t, f.root, "checkout", "--detach", published)
				f.git(t, f.root, "commit", "--allow-empty", "-m", "Another publisher")
				f.git(t, f.root, "push", "origin", "HEAD:refs/heads/"+branch)
				f.git(t, f.root, "checkout", branch)
				rejected = "no longer matches"
			case "local commit":
				f.git(t, f.root, "commit", "--allow-empty", "-m", "Direct local commit")
				rejected = "unpublished commits"
			}
			head := f.head(t)
			remote := f.git(t, f.remote, "rev-parse", "refs/heads/"+branch)
			write(t, filepath.Join(f.root, "task.txt"), "change\n")
			receipt, err := SubmitTask(ctx, client, Input{Project: "demo", TaskID: task.ID, Root: f.root, Message: "Submit task changes", Paths: []string{"task.txt"}, Origin: &author}, "")
			if rejected != "" {
				if err == nil || !strings.Contains(err.Error(), rejected) {
					t.Fatalf("expected %q refusal: %v", rejected, err)
				}
				if f.head(t) != head || f.git(t, f.remote, "rev-parse", "refs/heads/"+branch) != remote {
					t.Fatal("a refused submission committed or published")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if actual := f.git(t, f.remote, "rev-parse", "refs/heads/"+branch); actual != receipt.Reference || f.git(t, f.root, "rev-parse", "HEAD^") != head {
				t.Fatalf("published %s, expected task commit %s on %s", actual, receipt.Reference, head)
			}
			saved, err := client.Task(ctx, "demo", task.ID)
			if err != nil || saved.Submission == nil || saved.Submission.Commit != receipt.Reference {
				t.Fatalf("submission was not recorded: %+v %v", saved, err)
			}
		})
	}
}

func TestIntegrationMergesMovedTargetAndConcludesStagedMerge(t *testing.T) {
	f, repository, submission := integrationFixture(t)
	ctx := t.Context()
	f.git(t, f.root, "checkout", "main")
	write(t, filepath.Join(f.root, "task.txt"), "upstream\n")
	f.git(t, f.root, "add", "task.txt")
	f.git(t, f.root, "commit", "-m", "Conflicting upstream work")
	target := f.head(t)
	f.git(t, f.root, "push")
	f.git(t, f.root, "checkout", submission.Branch)
	_, err := repository.publishIntegration(ctx, "example.invalid/team/project", submission, false)
	if !errors.Is(err, errIntegrationTargetMoved) || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("expected the tool to merge and report conflicts: %v", err)
	}
	if _, err := repository.publishIntegration(ctx, "example.invalid/team/project", submission, false); !errors.Is(err, errIntegrationTargetMoved) {
		t.Fatalf("unresolved conflicts were not reported as recoverable: %v", err)
	}
	// The agent resolves and stages; it never commits.
	write(t, filepath.Join(f.root, "task.txt"), "resolved\n")
	f.git(t, f.root, "add", "task.txt")
	commit, err := repository.publishIntegration(ctx, "example.invalid/team/project", submission, false)
	if err != nil || commit != f.head(t) || f.remoteHead(t) != commit {
		t.Fatalf("staged merge was not concluded and published: %s %v", commit, err)
	}
	if parents := f.git(t, f.root, "rev-parse", commit+"^1", commit+"^2"); parents != submission.Commit+"\n"+target {
		t.Fatalf("published commit is not a merge of the target into the approved submission: %s", parents)
	}
}

func TestIntegrationMergesCleanlyMovedTargetBeforePublishing(t *testing.T) {
	f, repository, submission := integrationFixture(t)
	ctx := t.Context()
	f.git(t, f.root, "checkout", "main")
	write(t, filepath.Join(f.root, "upstream.txt"), "upstream\n")
	f.git(t, f.root, "add", "upstream.txt")
	f.git(t, f.root, "commit", "-m", "Upstream work")
	target := f.head(t)
	f.git(t, f.root, "push")
	f.git(t, f.root, "checkout", submission.Branch)
	if _, err := repository.publishIntegration(ctx, "example.invalid/team/project", submission, false); !errors.Is(err, errIntegrationTargetMoved) || f.remoteHead(t) != target {
		t.Fatalf("expected a merge awaiting verification without publication: %v", err)
	}
	head := f.head(t)
	if f.git(t, f.root, "rev-parse", "HEAD^2") != target {
		t.Fatal("the moved target was not merged into the checkout")
	}
	commit, err := repository.publishIntegration(ctx, "example.invalid/team/project", submission, false)
	if err != nil || commit != head || f.remoteHead(t) != head {
		t.Fatalf("verified merge was not published: %s %v", commit, err)
	}
}

func TestPullRequestIntegrationPublishesTheVerifiedMerge(t *testing.T) {
	for _, route := range []string{"pull request mode", "protected target fallback"} {
		t.Run(route, func(t *testing.T) {
			isolateIntegrationGit(t)
			f, repository, submission := integrationFixture(t)
			ctx := t.Context()
			preferPR := route == "pull request mode"
			f.git(t, f.root, "config", "core.hooksPath", t.TempDir())
			f.git(t, f.root, "checkout", "main")
			write(t, filepath.Join(f.root, "task.txt"), "upstream\n")
			f.git(t, f.root, "add", "task.txt")
			f.git(t, f.root, "commit", "-m", "Conflicting upstream work")
			target := f.head(t)
			f.git(t, f.root, "push")
			f.git(t, f.root, "checkout", submission.Branch)
			f.git(t, f.remote, "config", "core.hooksPath", filepath.Join(f.remote, "hooks"))
			hook := filepath.Join(f.remote, "hooks", "update")
			write(t, hook, "#!/bin/sh\n[ \"$1\" != refs/heads/main ]\n")
			if err := os.Chmod(hook, 0755); err != nil {
				t.Fatal(err)
			}
			callsPath := testfixture.InstallGH(t, "example.invalid/team/project", "[]", "")
			t.Setenv("AMUX_TEST_GH_PR_URL", "https://example.invalid/team/project/pull/43")
			publish := func() (string, error) {
				return repository.publishIntegration(ctx, "example.invalid/team/project", submission, preferPR)
			}
			if _, err := publish(); !errors.Is(err, errIntegrationTargetMoved) {
				t.Fatalf("expected conflicts from the moved target: %v", err)
			}
			write(t, filepath.Join(f.root, "task.txt"), "resolved\n")
			f.git(t, f.root, "add", "task.txt")
			if _, err := publish(); err == nil || !strings.Contains(err.Error(), "pull/43 is waiting") {
				t.Fatalf("expected a pending pull request: %v", err)
			}
			merge := f.head(t)
			head := submission.Branch + "-integration"
			if f.git(t, f.remote, "rev-parse", "refs/heads/"+head) != merge || f.git(t, f.root, "rev-parse", merge+"^2") != target {
				t.Fatal("the verified merge was not published as the pull request head")
			}
			if f.git(t, f.remote, "rev-parse", "refs/heads/"+submission.Branch) != submission.Commit || f.remoteHead(t) != target {
				t.Fatal("the approved submission or the protected target moved")
			}
			calls, err := os.ReadFile(callsPath)
			if err != nil {
				t.Fatal(err)
			}
			listed, created := false, false
			for _, line := range strings.Split(string(calls), "\n") {
				usesMerge := slices.Contains(strings.Fields(line), "--head="+head)
				listed = listed || strings.HasPrefix(line, "pr list ") && usesMerge
				if strings.HasPrefix(line, "pr create ") {
					if !usesMerge || !strings.Contains(line, submission.Commit) {
						t.Fatalf("pull request does not carry the verified merge and approved submission: %s", line)
					}
					created = true
				}
			}
			if !listed || !created {
				t.Fatalf("the verified merge was not inspected and opened as a pull request: %s", calls)
			}
			// Retries wait for the open request, then settle on its squash.
			page := func(state, squash string) {
				t.Helper()
				request := map[string]any{"url": "https://example.invalid/team/project/pull/43", "state": state, "headRefOid": merge}
				if squash != "" {
					request["mergeCommit"] = map[string]string{"oid": squash}
				}
				raw, err := json.Marshal([]map[string]any{request})
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("AMUX_TEST_GH_PAGES", string(raw))
			}
			page("OPEN", "")
			if _, err := publish(); err == nil || !strings.Contains(err.Error(), "pull/43 is waiting") {
				t.Fatalf("retry did not wait for the open pull request: %v", err)
			}
			if err := os.Remove(hook); err != nil {
				t.Fatal(err)
			}
			f.git(t, f.root, "checkout", "main")
			f.git(t, f.root, "merge", "--squash", merge)
			f.git(t, f.root, "commit", "-m", "Squash PR 43")
			squashed := f.head(t)
			f.git(t, f.root, "push")
			f.git(t, f.root, "checkout", submission.Branch)
			page("MERGED", squashed)
			if result, err := publish(); err != nil || result != squashed || f.head(t) != merge {
				t.Fatalf("verified result = %q, expected squash %q: %v", result, squashed, err)
			}
		})
	}
}
