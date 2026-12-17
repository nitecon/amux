package submission

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestVerifySubmissionBase(t *testing.T) {
	published := strings.Repeat("a", 40)
	advanced := strings.Repeat("b", 40)
	divergent := strings.Repeat("c", 40)
	gitErr := errors.New("Git ref unavailable")
	tests := []struct {
		name, head, upstream, advertisedTask, advertisedTarget, wantError string
		deferPublication, ancestral, create                               bool
	}{
		{name: "published task tip", head: published, upstream: published, advertisedTask: published},
		{name: "approved advance to target", head: advanced, upstream: published, advertisedTask: published, advertisedTarget: advanced, ancestral: true},
		{name: "unpublished advance", head: divergent, upstream: published, advertisedTask: published, advertisedTarget: advanced, wantError: "HEAD must match"},
		{name: "divergent target", head: advanced, upstream: published, advertisedTask: published, advertisedTarget: advanced, wantError: "HEAD must match"},
		{name: "task tip moved", head: published, upstream: published, advertisedTask: advanced, wantError: "no longer matches"},
		{name: "deferred checkout starts at published ancestor", head: published, advertisedTarget: advanced, deferPublication: true, ancestral: true, create: true},
		{name: "deferred checkout finds existing branch", head: published, advertisedTask: advanced, deferPublication: true, create: true, wantError: "base branch has published"},
		{name: "no upstream without deferral", head: published, wantError: "Git ref unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			binding := storage.TaskCheckoutBinding{Remote: "origin", Branch: "amux/task", IntegrationTarget: "main"}
			var fetched string
			r := &repo{runGit: func(_ context.Context, args ...string) ([]byte, error) {
				switch strings.Join(args, " ") {
				case "rev-parse --verify HEAD^{commit}":
					return []byte(tt.head + "\n"), nil
				case "rev-parse --verify @{upstream}^{commit}":
					if tt.upstream == "" {
						return nil, gitErr
					}
					return []byte(tt.upstream + "\n"), nil
				case "check-ref-format refs/heads/amux/task", "check-ref-format refs/heads/main":
					return nil, nil
				case "fetch --no-tags -- origin refs/heads/amux/task":
					fetched = tt.advertisedTask
					return nil, nil
				case "fetch --no-tags -- origin refs/heads/main":
					fetched = tt.advertisedTarget
					return nil, nil
				case "rev-parse --verify FETCH_HEAD^{commit}":
					return []byte(fetched + "\n"), nil
				case "ls-remote --exit-code --refs -- origin refs/heads/amux/task", "ls-remote --refs -- origin refs/heads/amux/task":
					if tt.advertisedTask == "" {
						return nil, nil
					}
					return []byte(tt.advertisedTask + "\trefs/heads/amux/task\n"), nil
				case "ls-remote --exit-code --refs -- origin refs/heads/main":
					return []byte(tt.advertisedTarget + "\trefs/heads/main\n"), nil
				case "merge-base --is-ancestor " + published + " " + advanced:
					if !tt.ancestral {
						return nil, gitErr
					}
					return nil, nil
				default:
					t.Fatalf("unexpected Git command: %q", args)
					return nil, nil
				}
			}}
			var starts []string
			if tt.deferPublication {
				starts = []string{"main"}
			}
			got, create, err := r.verifySubmissionBase(t.Context(), &binding, starts)
			if tt.wantError != "" {
				if got != "" || create != tt.create || err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Errorf("verifySubmissionBase\n Recv: %q, %t, %v\n Want: empty commit, create=%t, error containing %q", got, create, err, tt.create, tt.wantError)
				}
				return
			}
			if got != tt.upstream || create != tt.create || err != nil {
				t.Errorf("verifySubmissionBase\n Recv: %q, %t, %v\n Want: %q, %t, nil", got, create, err, tt.upstream, tt.create)
			}
		})
	}
}

func isolateIntegrationGit(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			t.Setenv(key, value)
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
}

func integrationFixture(t *testing.T) (fixture, *repo, storage.TaskSubmission) {
	t.Helper()
	f := newFixture(t)
	branch := "amux/" + taskID()
	f.git(t, f.root, "checkout", "-b", branch)
	write(t, filepath.Join(f.root, "task.txt"), "task\n")
	f.git(t, f.root, "add", "task.txt")
	f.git(t, f.root, "commit", "-m", "Task work")
	f.git(t, f.root, "push", "-u", "origin", branch)
	return f, &repo{root: f.root}, storage.TaskSubmission{Commit: f.head(t), Remote: "origin", Branch: branch, Target: "main"}
}

func integrationGateway(t *testing.T, f fixture) (*storage.Store, *gatewayclient.Client, string, string) {
	t.Helper()
	ctx := t.Context()
	f.git(t, f.remote, "config", "http.receivepack", "true")
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gitServer := httptest.NewServer(&cgi.Handler{Path: binary, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(f.remote), "GIT_HTTP_EXPORT_ALL=1"}})
	t.Cleanup(gitServer.Close)
	remote := gitServer.URL + "/" + filepath.Base(f.remote)
	f.git(t, f.root, "remote", "set-url", "origin", remote)
	repository, err := projectid.CanonicalRemote(remote)
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "gateway.db")
	store, err := storage.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPluginEnabled(ctx, "review", false); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "integration-test-key")
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(handler)
	t.Cleanup(gateway.Close)
	client, err := gatewayclient.New(gateway.URL, "integration-test-key", gateway.Client())
	if err != nil {
		t.Fatal(err)
	}
	return store, client, repository, dbPath
}

func TestIntegrationUsesTheCurrentTargetAndReconcilesPublishedResult(t *testing.T) {
	f, repository, submission := integrationFixture(t)
	ctx := t.Context()
	f.git(t, f.root, "checkout", "main")
	write(t, filepath.Join(f.root, "upstream.txt"), "upstream\n")
	f.git(t, f.root, "add", "upstream.txt")
	f.git(t, f.root, "commit", "-m", "Upstream work")
	target := f.head(t)
	f.git(t, f.root, "push")
	f.git(t, f.root, "checkout", submission.Branch)
	if _, err := repository.publishIntegration(ctx, "example.invalid/team/project", submission, false); !errors.Is(err, errIntegrationTargetMoved) {
		t.Fatalf("expected a recoverable stale target: %v", err)
	}
	if actual := f.remoteHead(t); actual != target {
		t.Fatalf("advanced upstream was overwritten: %s != %s", actual, target)
	}
	f.git(t, f.root, "merge", "--no-edit", "origin/main")
	head := f.head(t)
	commit, err := repository.publishIntegration(ctx, "example.invalid/team/project", submission, false)
	if err != nil || commit != head || f.remoteHead(t) != head {
		t.Fatalf("published integration %s, expected %s: %v", commit, head, err)
	}
	// Retrying after Git succeeded and the workflow could not record the
	// outcome verifies and returns the same commit without another push.
	commit, err = repository.publishIntegration(ctx, "example.invalid/team/project", submission, false)
	if err != nil || commit != head {
		t.Fatalf("reconciled commit %s, expected %s: %v", commit, head, err)
	}
}

func TestIntegrationRejectsMissingOrMovedSubmissionAndDirtyCheckout(t *testing.T) {
	for _, obstruction := range []string{"missing", "moved", "dirty", "divergent"} {
		t.Run(obstruction, func(t *testing.T) {
			f, repository, submission := integrationFixture(t)
			before := f.remoteHead(t)
			switch obstruction {
			case "missing":
				f.git(t, f.root, "push", "origin", "--delete", submission.Branch)
			case "moved":
				f.git(t, f.root, "commit", "--allow-empty", "-m", "Newer task work")
				f.git(t, f.root, "push")
			case "dirty":
				write(t, filepath.Join(f.root, "uncommitted.txt"), "unpublished\n")
			case "divergent":
				f.git(t, f.root, "commit", "--allow-empty", "-m", "Unpublished local work")
			}
			if _, err := repository.publishIntegration(t.Context(), "example.invalid/team/project", submission, false); err == nil {
				t.Fatalf("published despite %s checkout", obstruction)
			}
			if actual := f.remoteHead(t); actual != before {
				t.Fatalf("target changed despite %s checkout: %s != %s", obstruction, actual, before)
			}
		})
	}
}

func TestProtectedIntegrationUsesPullRequestAndVerifiesSquash(t *testing.T) {
	isolateIntegrationGit(t)
	f, repository, submission := integrationFixture(t)
	ctx := t.Context()
	before := f.remoteHead(t)
	// Production Git deliberately drops GIT_* configuration overrides. Keep
	// its hook paths local too, including Git's remote receive process.
	f.git(t, f.root, "config", "core.hooksPath", t.TempDir())
	f.git(t, f.remote, "config", "core.hooksPath", filepath.Join(f.remote, "hooks"))
	hook := filepath.Join(f.remote, "hooks", "update")
	write(t, hook, "#!/bin/sh\n[ \"$1\" != refs/heads/main ]\n")
	if err := os.Chmod(hook, 0755); err != nil {
		t.Fatal(err)
	}
	callsPath := testfixture.InstallGH(t, "example.invalid/team/project", "[]", "")
	t.Setenv("AMUX_TEST_GH_PR_URL", "https://example.invalid/team/project/pull/42")
	if _, err := repository.publishIntegration(ctx, "example.invalid/team/project", submission, false); err == nil || !strings.Contains(err.Error(), "pull/42 is waiting") {
		t.Fatalf("expected a pending pull request for the protected target: %v", err)
	}
	if f.remoteHead(t) != before {
		t.Fatal("protected target moved before pull request merge")
	}
	calls, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"list", "create"} {
		seen := false
		for _, line := range strings.Split(string(calls), "\n") {
			if !strings.HasPrefix(line, "pr "+operation+" ") {
				continue
			}
			seen = true
			for _, expected := range []string{"--repo=example.invalid/team/project", "--head=" + submission.Branch, "--base=main"} {
				if !slices.Contains(strings.Fields(line), expected) {
					t.Fatalf("missing %q in gh %s invocation: %s", expected, operation, line)
				}
			}
		}
		if !seen {
			t.Fatalf("missing gh pr %s invocation: %s", operation, calls)
		}
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	f.git(t, f.root, "checkout", "main")
	f.git(t, f.root, "merge", "--squash", submission.Branch)
	f.git(t, f.root, "commit", "-m", "Squash PR 42")
	squashed := f.head(t)
	f.git(t, f.root, "push")
	f.git(t, f.root, "checkout", submission.Branch)
	receipt, err := json.Marshal([]map[string]any{{
		"url": "https://example.invalid/team/project/pull/42", "state": "MERGED",
		"headRefOid": submission.Commit, "mergeCommit": map[string]string{"oid": squashed},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMUX_TEST_GH_PAGES", string(receipt))
	result, err := repository.publishIntegration(ctx, "example.invalid/team/project", submission, false)
	if err != nil || result != squashed {
		t.Fatalf("verified PR result = %q, expected squash %q: %v", result, squashed, err)
	}
}

func TestLargeIntegrationVerifiesDefaultWithoutPullRequest(t *testing.T) {
	f := newFixture(t)
	repository := &repo{root: f.root}
	commit := f.remoteHead(t)
	submission := storage.TaskSubmission{Commit: commit, Remote: "origin", Branch: "main", Target: "main", Large: true}
	result, err := repository.publishIntegration(t.Context(), "example.invalid/team/project", submission, true)
	if err != nil || result != commit {
		t.Fatalf("verified published default = %q, expected %q: %v", result, commit, err)
	}
	submission.Commit = strings.Repeat("b", 40)
	if _, err := repository.publishIntegration(t.Context(), "example.invalid/team/project", submission, true); err == nil {
		t.Fatal("accepted an unpublished default-branch commit")
	}
}

func TestGatewayIntegrationRecoversAfterPublishedMergeAndSQLiteFailure(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	store, client, repository, dbPath := integrationGateway(t, f)
	author := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Test integration", Reporter: "test"}, &author)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, "demo", task.ID, "in_progress", &author); err != nil {
		t.Fatal(err)
	}
	branch := "amux/" + task.ID
	f.git(t, f.root, "checkout", "-b", branch)
	f.git(t, f.root, "push", "-u", "origin", branch)
	if _, err := store.BindTaskCheckout(ctx, "demo", task.ID, storage.TaskCheckoutBinding{
		Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true,
	}, &author); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.root, "task.txt"), "change\n")
	submitted, err := SubmitTask(ctx, client, Input{Project: "demo", TaskID: task.ID, Root: f.root, Message: "Submit task changes", Paths: []string{"task.txt"}, Origin: &author}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.TaskUpdate(ctx, "demo", task.ID, storage.TaskWorkflowUpdate{Status: "done"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, "demo", task.ID, "in_progress", &author); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_settlement BEFORE UPDATE OF merged_commit ON task_integrations
 BEGIN SELECT RAISE(ABORT,'simulated settlement failure'); END`); err != nil {
		t.Fatal(err)
	}
	integrate := Input{Project: "demo", TaskID: task.ID, Root: f.root, Integrate: true, Origin: &author}
	receipt, err := SubmitTask(ctx, client, integrate, "")
	if err == nil || receipt.Reference != submitted.Reference || f.remoteHead(t) != submitted.Reference {
		t.Fatalf("expected only Git to commit: submitted %+v, integrated %+v, error %v", submitted, receipt, err)
	}
	pending, err := client.Task(ctx, "demo", task.ID)
	if err != nil || !pending.MergePending || pending.MergedCommit != "" {
		t.Fatalf("SQLite did not leave a retryable merge: %+v %v", pending, err)
	}
	if _, err := db.ExecContext(ctx, "DROP TRIGGER fail_settlement"); err != nil {
		t.Fatal(err)
	}
	receipt, err = SubmitTask(ctx, client, integrate, "")
	if err != nil || receipt.Reference != submitted.Reference {
		t.Fatalf("remote reconciliation did not settle: %+v %v", receipt, err)
	}
	parked, err := client.Task(ctx, "demo", task.ID)
	if err != nil || parked.Status != "user_review" || parked.MergePending || parked.MergedCommit != submitted.Reference {
		t.Fatalf("expected a published merge awaiting evaluation: %+v %v", parked, err)
	}
	reviews, err := store.TaskReviewChildren(ctx, "demo", task.ID)
	if err != nil || len(reviews) != 1 || !reviews[0].IntegrationEvaluation {
		t.Fatalf("expected a single independent evaluation: %+v %v", reviews, err)
	}
	evaluation := reviews[0]
	evaluator := agent.Origin{SessionID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", InstanceID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Provider: "claude", OS: "linux"}
	if _, err := store.TransitionTask(ctx, "demo", evaluation.ID, "in_progress", &evaluator); err != nil {
		t.Fatal(err)
	}
	evaluationBranch := "amux/" + evaluation.ID
	f.git(t, f.root, "checkout", "-b", evaluationBranch, evaluation.CheckoutCommit)
	f.git(t, f.root, "push", "-u", "origin", evaluationBranch)
	if _, err := store.BindTaskCheckout(ctx, "demo", evaluation.ID, storage.TaskCheckoutBinding{
		Repository: repository, Remote: "origin", Branch: evaluationBranch, Prefix: "amux/", DefaultBranch: "main", Published: true,
	}, &evaluator); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.root, "task.txt"), "verified correction\n")
	correction, err := SubmitTask(ctx, client, Input{
		Project: "demo", TaskID: evaluation.ID, Root: f.root, Message: "Correct integrated work", Paths: []string{"task.txt"}, Origin: &evaluator,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.FinishSubmissionReview(ctx, "demo", evaluation.ID, "approved", "The correction was verified.", nil, &evaluator); !errors.Is(err, storage.ErrTaskConflict) {
		t.Fatalf("evaluation accepted a correction before target publication: %v", err)
	}
	if _, err := SubmitTask(ctx, client, Input{Project: "demo", TaskID: evaluation.ID, Root: f.root, Integrate: true, Origin: &evaluator}, ""); err != nil {
		t.Fatal(err)
	}
	if f.remoteHead(t) != correction.Reference {
		t.Fatal("the independent evaluator's correction was not published to the target")
	}
	if err := VerifyTaskReview(ctx, client, "demo", evaluation.ID, f.root); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FinishSubmissionReview(ctx, "demo", evaluation.ID, "approved", "The published correction was verified.", nil, &evaluator); err != nil {
		t.Fatal(err)
	}
	complete, err := client.Task(ctx, "demo", task.ID)
	if err != nil || complete.Status != "done" {
		t.Fatalf("expected correction and evaluation to complete the source task: %+v %v", complete, err)
	}
}

func TestGatewayLargeCheckoutSubmitsAndIntegratesOnDefaultBranch(t *testing.T) {
	ctx := t.Context()
	isolateIntegrationGit(t)
	f := newFixture(t)
	f.git(t, f.root, "config", "core.hooksPath", t.TempDir())
	f.git(t, f.remote, "config", "core.hooksPath", filepath.Join(f.remote, "hooks"))
	store, client, repository, _ := integrationGateway(t, f)
	author := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Large checkout submission", Reporter: "test"}, &author)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, "demo", task.ID, "in_progress", &author); err != nil {
		t.Fatal(err)
	}
	if err := client.ObserveLargeRepository(ctx, "demo", repository, author); err != nil {
		t.Fatal(err)
	}
	projects, err := client.Projects(ctx)
	if err != nil || len(projects) != 1 || !projects[0].LargeRepository {
		t.Fatalf("large repository observation=%+v error=%v", projects, err)
	}
	binding := storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: "main", Prefix: "amux/", DefaultBranch: "main", LargeRepository: true, Published: true}
	if _, err := client.BindTaskCheckout(ctx, "demo", task.ID, binding, author); err != nil {
		t.Fatal(err)
	}
	preferences := DefaultPreferences()
	preferences.Mode = PullRequestMode
	preferencesPath := filepath.Join(t.TempDir(), "preferences.json")
	if err := SavePreferences(preferencesPath, preferences); err != nil {
		t.Fatal(err)
	}
	if saved, err := LoadPreferences(preferencesPath); err != nil || saved.Mode != PullRequestMode {
		t.Fatalf("saved PR preference=%+v error=%v", saved, err)
	}
	calls := testfixture.InstallGH(t, repository, "[]", "")
	write(t, filepath.Join(f.root, "task.txt"), "large checkout change\n")
	unrelated := filepath.Join(f.root, "unrelated.txt")
	write(t, unrelated, "keep unrelated work\n")
	submitted, err := SubmitTask(ctx, client, Input{Project: "demo", TaskID: task.ID, Root: f.root, Message: "Submit large checkout work", Paths: []string{"task.txt"}, Origin: &author}, preferencesPath)
	if err != nil {
		t.Fatal(err)
	}
	if submitted.TaskID != task.ID || submitted.CommentID == "" || !slices.Equal(submitted.Files, []string{"task.txt"}) || submitted.Reference != f.remoteHead(t) {
		t.Fatalf("submission receipt=%+v remote=%s", submitted, f.remoteHead(t))
	}
	if content, err := os.ReadFile(unrelated); err != nil || string(content) != "keep unrelated work\n" {
		t.Fatalf("unrelated checkout work changed: %q %v", content, err)
	}
	pending, err := client.Task(ctx, "demo", task.ID)
	if err != nil || pending.Status != "user_review" || pending.Submission == nil || !pending.Submission.Large || pending.Submission.Branch != "main" || pending.Submission.Target != "main" || pending.Submission.Commit != submitted.Reference {
		t.Fatalf("submitted task=%+v error=%v", pending, err)
	}
	// Integration requires a clean checkout. Move this test-owned unrelated
	// file aside only after verifying submission preserved its contents.
	preserved := filepath.Join(t.TempDir(), "unrelated.txt")
	if err := os.Rename(unrelated, preserved); err != nil {
		t.Fatal(err)
	}
	if _, err := client.TaskUpdate(ctx, "demo", task.ID, storage.TaskWorkflowUpdate{Status: "done"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, "demo", task.ID, "in_progress", &author); err != nil {
		t.Fatal(err)
	}
	integrated, err := SubmitTask(ctx, client, Input{Project: "demo", TaskID: task.ID, Root: f.root, Integrate: true, Origin: &author}, preferencesPath)
	if err != nil || integrated.TaskID != task.ID || integrated.Reference != submitted.Reference || f.remoteHead(t) != submitted.Reference {
		t.Fatalf("integration=%+v submission=%+v remote=%s error=%v", integrated, submitted, f.remoteHead(t), err)
	}
	settled, err := client.Task(ctx, "demo", task.ID)
	if err != nil || settled.Status != "user_review" || settled.MergePending || settled.MergedCommit != submitted.Reference {
		t.Fatalf("integrated task=%+v error=%v", settled, err)
	}
	if content := f.git(t, f.remote, "show", "refs/heads/main:task.txt"); content != "large checkout change" {
		t.Fatalf("default branch task file = %q", content)
	}
	if entry := f.git(t, f.remote, "ls-tree", "--name-only", "refs/heads/main", "--", "unrelated.txt"); entry != "" {
		t.Fatalf("unrelated file appeared in default branch: %q", entry)
	}
	if _, err := client.TaskUpdate(ctx, "demo", task.ID, storage.TaskWorkflowUpdate{Status: "done"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	awaitingEvaluation, err := client.Task(ctx, "demo", task.ID)
	if err != nil || awaitingEvaluation.Status != "user_review" || awaitingEvaluation.MergePending {
		t.Fatalf("human approval bypassed independent evaluation: %+v %v", awaitingEvaluation, err)
	}
	reviews, err := store.TaskReviewChildren(ctx, "demo", task.ID)
	if err != nil || len(reviews) != 1 || !reviews[0].IntegrationEvaluation || reviews[0].CheckoutCommit != submitted.Reference || reviews[0].CheckoutBaseBranch != "main" {
		t.Fatalf("integrated evaluation=%+v error=%v", reviews, err)
	}
	evaluator := agent.Origin{SessionID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", InstanceID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Provider: "claude", OS: "linux"}
	if _, err := store.TransitionTask(ctx, "demo", reviews[0].ID, "in_progress", &evaluator); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FinishSubmissionReview(ctx, "demo", reviews[0].ID, "approved", "Verified the integrated default-branch commit.", nil, &evaluator); err != nil {
		t.Fatal(err)
	}
	if _, err := client.TaskUpdate(ctx, "demo", task.ID, storage.TaskWorkflowUpdate{Status: "done"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	completed, err := client.Task(ctx, "demo", task.ID)
	if err != nil || completed.Status != "done" || completed.MergePending || completed.MergedCommit != submitted.Reference || f.remoteHead(t) != submitted.Reference {
		t.Fatalf("approved task=%+v remote=%s error=%v", completed, f.remoteHead(t), err)
	}
	if content, err := os.ReadFile(preserved); err != nil || string(content) != "keep unrelated work\n" {
		t.Fatalf("unrelated file not preserved: %q %v", content, err)
	}
	if branch := f.git(t, f.root, "branch", "--show-current"); branch != "main" {
		t.Fatalf("default checkout switched to %q", branch)
	}
	if branches := f.git(t, f.remote, "for-each-ref", "--format=%(refname:short)", "refs/heads"); branches != "main" {
		t.Fatalf("unexpected remote task branch: %q", branches)
	}
	if branches := f.git(t, f.root, "for-each-ref", "--format=%(refname:short)", "refs/heads"); branches != "main" {
		t.Fatalf("unexpected local task branch: %q", branches)
	}
	if data, err := os.ReadFile(calls); !os.IsNotExist(err) {
		t.Fatalf("unexpected GitHub CLI invocation: %q %v", data, err)
	}
}

func TestExternalIntegrationEvaluatedOnce(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("reopened=%v", reopen), func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			store, client, repository, _ := integrationGateway(t, f)
			if err := store.SetPluginEnabled(ctx, "review", true); err != nil {
				t.Fatal(err)
			}
			author := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
			task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Externally integrated", Reporter: "test"}, &author)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.TransitionTask(ctx, "demo", task.ID, "in_progress", &author); err != nil {
				t.Fatal(err)
			}
			branch := "amux/" + task.ID
			f.git(t, f.root, "checkout", "-b", branch)
			f.git(t, f.root, "push", "-u", "origin", branch)
			if _, err = store.BindTaskCheckout(ctx, "demo", task.ID, storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true}, &author); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(f.root, "task.txt"), "submitted\n")
			submitted, err := SubmitTask(ctx, client, Input{Project: "demo", TaskID: task.ID, Root: f.root, Message: "Submit task", Paths: []string{"task.txt"}, Origin: &author}, "")
			if err != nil {
				t.Fatal(err)
			}
			children, err := store.TaskReviewChildren(ctx, "demo", task.ID)
			if err != nil || len(children) != 1 {
				t.Fatalf("submission review: %+v %v", children, err)
			}
			reviewID := children[0].ID
			conversation, err := store.CreateConversation(ctx, "demo", reviewID, &author)
			if err != nil {
				t.Fatal(err)
			}
			invoke := func(name string, fields map[string]any) storage.ToolResult {
				t.Helper()
				fields["id"] = reviewID
				args, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				result, err := client.CallTaskTool(ctx, "demo", conversation.ID, author, name, args)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			// A contributor may take the review only as the sole live session with a fresh context.
			if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: author.SessionID, Sequence: 1, Agents: []storage.PresenceAgent{{ProjectIdent: "demo", Origin: author, ReviewContextClear: true}}}); err != nil {
				t.Fatal(err)
			}
			if result := invoke("task_claim", map[string]any{}); result.IsError {
				t.Fatal(result)
			}
			if result := invoke("task_done", map[string]any{"changeset": nil}); !result.IsError || !strings.Contains(result.Content[0].Text, "task_release") {
				t.Fatalf("expected decline guidance: %+v", result)
			}
			if result := invoke("task_release", map[string]any{"reason": "I authored the submission"}); result.IsError {
				t.Fatal(result)
			}
			if result := invoke("task_claim", map[string]any{}); !result.IsError {
				t.Fatal("declining session reclaimed the submission review")
			}

			if reopen {
				if _, err := client.ResumeTask(ctx, "demo", task.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := ReconcileExternalIntegrations(ctx, client, "demo", f.root); err != nil {
				t.Fatal(err)
			}
			beforeMerge, err := client.Task(ctx, "demo", task.ID)
			if err != nil || beforeMerge.MergePending || beforeMerge.MergedCommit != "" || (reopen && beforeMerge.Submission != nil) {
				t.Fatalf("unmerged submission became actionable: %+v %v", beforeMerge, err)
			}

			write(t, filepath.Join(f.root, "other.txt"), "follow-up\n")
			f.git(t, f.root, "add", "other.txt")
			f.git(t, f.root, "commit", "-m", "External follow-up")
			f.git(t, f.root, "push", "origin", "HEAD:refs/heads/main")
			tip := f.head(t)
			if tip == submitted.Reference {
				t.Fatal("fixture needs a descendant")
			}
			for range 2 {
				if err := ReconcileExternalIntegrations(ctx, client, "demo", f.root); err != nil {
					t.Fatal(err)
				}
			}
			reviews, err := store.TaskReviewChildren(ctx, "demo", task.ID)
			if err != nil || len(reviews) != 2 {
				t.Fatalf("expected retired review and one evaluation: %+v %v", reviews, err)
			}
			var evaluation storage.Task
			for _, r := range reviews {
				if r.IntegrationEvaluation {
					evaluation = r
				} else if r.Status != "done" {
					t.Fatalf("orphaned review %s: %s", r.ID, r.Status)
				}
			}
			if evaluation.CheckoutCommit != tip {
				t.Fatalf("evaluation pin %s, expected %s", evaluation.CheckoutCommit, tip)
			}
			peer := author
			peer.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
			peer.Provider = "claude"
			if _, err := store.TransitionTask(ctx, "demo", evaluation.ID, "in_progress", &peer); err != nil {
				t.Fatal(err)
			}
			if _, err := store.FinishSubmissionReview(ctx, "demo", evaluation.ID, "approved", "Verified merged result", nil, &peer); err != nil {
				t.Fatal(err)
			}
			source, err := client.Task(ctx, "demo", task.ID)
			if err != nil || source.Status != "done" {
				t.Fatalf("source %+v, %v", source, err)
			}
		})
	}
}

func TestExternalIntegrationSkipsMismatchedRepository(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	store, client, repository, dbPath := integrationGateway(t, f)
	author := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	var ids []string
	for i := range 2 {
		task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: fmt.Sprintf("Task %d", i), Reporter: "test"}, &author)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.TransitionTask(ctx, "demo", task.ID, "in_progress", &author); err != nil {
			t.Fatal(err)
		}
		branch := "amux/" + task.ID
		f.git(t, f.root, "checkout", "-B", branch, "main")
		f.git(t, f.root, "push", "-u", "origin", branch)
		if _, err := store.BindTaskCheckout(ctx, "demo", task.ID, storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true}, &author); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("task%d.txt", i)
		write(t, filepath.Join(f.root, name), "submitted\n")
		if _, err := SubmitTask(ctx, client, Input{Project: "demo", TaskID: task.ID, Root: f.root, Message: "Submit " + name, Paths: []string{name}, Origin: &author}, ""); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, task.ID)
	}
	slices.Sort(ids)
	mismatched, matching := ids[0], ids[1]

	// Publish both submissions to the target outside amux.
	f.git(t, f.root, "checkout", "main")
	for _, id := range ids {
		f.git(t, f.root, "merge", "--no-edit", "origin/amux/"+id)
	}
	f.git(t, f.root, "push", "origin", "HEAD:refs/heads/main")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, "UPDATE task_checkout_bindings SET repository=? WHERE task_id=?", "example.invalid/other/project", mismatched); err != nil {
		t.Fatal(err)
	}

	err = ReconcileExternalIntegrations(ctx, client, "demo", f.root)
	if err == nil || !strings.Contains(err.Error(), "example.invalid/other/project") {
		t.Fatalf("expected the mismatched candidate to be reported: %v", err)
	}
	if task, err := client.Task(ctx, "demo", matching); err != nil || task.MergedCommit == "" {
		t.Fatalf("matching candidate was not recorded after a mismatch: %+v %v", task, err)
	}
	if task, err := client.Task(ctx, "demo", mismatched); err != nil || task.MergedCommit != "" {
		t.Fatalf("mismatched candidate was recorded: %+v %v", task, err)
	}
}
