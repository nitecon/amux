package submission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestPackagingRequiresLatestMatchingPush(t *testing.T) {
	const branch = "amux/test"
	for _, tc := range []struct {
		status, conclusion string
		success, pending   bool
	}{
		{"completed", "success", true, false},
		{"completed", "failure", false, false},
		{"completed", "cancelled", false, false},
		{"in_progress", "", false, true},
	} {
		t.Run(tc.status+tc.conclusion, func(t *testing.T) {
			record := func(id, event, ref, path, status, conclusion string) string {
				return `{"id":` + id + `,"run_attempt":1,"head_sha":"` + reportCITestSHA + `","path":"` + path + `","head_branch":"` + ref + `","event":"` + event + `","status":"` + status + `","conclusion":"` + conclusion + `"}`
			}
			const workflow = ".github/workflows/go-packaging.yml"
			pages := `{"workflow_runs":[` +
				record("2", "push", branch, workflow, tc.status, tc.conclusion) + "," +
				record("1", "push", branch, workflow, "completed", "success") + "," +
				record("3", "pull_request", branch, workflow, "completed", "success") + "," +
				record("4", "push", "main", workflow, "completed", "success") + "," +
				record("5", "push", branch, "other.yml", "completed", "success") + "]}"
			root := t.TempDir()
			load := loadCIRuns(func(_ context.Context, directory, repository, sha string) ([]CIRun, error) {
				if directory != root || repository != "nitecon/amux" || sha != reportCITestSHA {
					t.Fatalf("unexpected Actions lookup: %q, %q, %q", directory, repository, sha)
				}
				return decodeCIRuns(strings.NewReader(pages), sha)
			})
			err := load.requireSuccessfulPackaging(t.Context(), root, reportCITestSHA, branch)
			if (err == nil) != tc.success || errors.Is(err, errPackagingPending) != tc.pending {
				t.Fatalf("unexpected packaging result: %v", err)
			}
		})
	}
}

func TestPackagingAbsentRunExplainsResubmit(t *testing.T) {
	const branch = "amux/test"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	load := loadCIRuns(func(context.Context, string, string, string) ([]CIRun, error) {
		cancel()
		return nil, errNoCIRuns
	})
	err := load.requireSuccessfulPackaging(ctx, t.TempDir(), reportCITestSHA, branch)
	if err == nil || !strings.Contains(err.Error(), "merge the current main into the task branch and resubmit") || !strings.Contains(err.Error(), branch) {
		t.Fatalf("absent run error = %v", err)
	}
}

func packagingPage(sha, branch, status string) string {
	return fmt.Sprintf(`{"workflow_runs":[{"id":42,"run_attempt":1,"head_sha":%q,"path":".github/workflows/go-packaging.yml","head_branch":%q,"event":"push","status":%q,"conclusion":"success"}]}`, sha, branch, status)
}
func packagingEndpoint(sha string) string {
	return "repos/nitecon/amux/actions/runs?head_sha=" + sha + "&per_page=100"
}

func TestPackagingIntegrationCandidate(t *testing.T) {
	isolateIntegrationGit(t)
	f, r, s := integrationFixture(t)
	f.git(t, f.root, "checkout", "main")
	write(t, filepath.Join(f.root, "upstream.txt"), "main change\n")
	f.git(t, f.root, "add", "upstream.txt")
	f.git(t, f.root, "commit", "-m", "Advance main")
	f.git(t, f.root, "push")
	target := f.head(t)
	f.git(t, f.root, "checkout", s.Branch)
	f.git(t, f.root, "merge", "--no-edit", "origin/main")
	head := f.head(t)
	branch := "amux/integration/" + strings.TrimPrefix(s.Branch, "amux/") + "/" + head
	testfixture.InstallGH(t, "nitecon/amux", packagingPage(s.Commit, s.Branch, "completed"), packagingEndpoint(s.Commit))
	for _, status := range []string{"in_progress", "completed"} {
		responses, err := json.Marshal(map[string]string{"api --paginate --method GET " + packagingEndpoint(head): packagingPage(head, branch, status)})
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("AMUX_TEST_GH_RESPONSES", string(responses))
		got, err := r.publishIntegration(t.Context(), "github.com/nitecon/amux", s, false)
		if status == "in_progress" {
			if !errors.Is(err, errPackagingPending) || f.remoteHead(t) != target || f.git(t, f.remote, "rev-parse", "refs/heads/"+branch) != head {
				t.Fatalf("pending candidate: %s, %v", got, err)
			}
		} else if err != nil || got != head || f.remoteHead(t) != head || f.git(t, f.remote, "branch", "--list", branch) != "" {
			t.Fatalf("settled candidate: %s, %v", got, err)
		}
	}
}

// Exercise the deployed stdio entry point, task comment and review transition
// against a disposable gateway. Git pushes are confined to the fixture mirror.
func TestBinarySubmissionRecordsPackaging(t *testing.T) {
	requireIntegration(t)
	binary := filepath.Join(t.TempDir(), "amux.exe")
	if output, err := exec.Command("go", "build", "-o", binary, "github.com/nitecon/amux/cmd").CombinedOutput(); err != nil {
		t.Fatalf("build amux: %v: %s", err, output)
	}
	for _, success := range []bool{true, false} {
		name := "available"
		if !success {
			name = "lookup-failed"
		}
		t.Run(name, func(t *testing.T) {
			isolateIntegrationGit(t)
			ctx := t.Context()
			f := newFixture(t)
			store, client, _, _ := integrationGateway(t, f)
			repo := "github.com/nitecon/amux"
			const url = "https://github.com/nitecon/amux.git"
			f.git(t, f.root, "config", "url."+filepath.ToSlash(f.remote)+".insteadOf", url)
			f.git(t, f.root, "remote", "set-url", "origin", url)
			if err := store.InsertProject(ctx, storage.Project{Ident: "scratch", ChannelName: "scratch", Kind: "repo", CanonicalRemote: &repo}); err != nil {
				t.Fatal(err)
			}
			origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
			task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "scratch", Title: "CI verification", Reporter: "fixture"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.TransitionTask(ctx, "scratch", task.ID, "in_progress", &origin); err != nil {
				t.Fatal(err)
			}
			conversation, err := store.CreateConversation(ctx, "scratch", task.ID, &origin)
			if err != nil {
				t.Fatal(err)
			}
			branch := "amux/" + task.ID
			f.git(t, f.root, "checkout", "-b", branch)
			f.git(t, f.root, "push", "-u", "origin", branch)
			if _, err := store.BindTaskCheckout(ctx, "scratch", task.ID, storage.TaskCheckoutBinding{Repository: repo, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true}, &origin); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(f.root, "task.txt"), "CI verification\n")
			f.git(t, f.root, "add", "task.txt")
			f.git(t, f.root, "commit", "-m", "CI verification", "-m", "AmuxID: "+task.ID)
			sha := f.head(t)
			page := packagingPage(sha, branch, "in_progress")
			if !success {
				page = "unavailable"
			}
			testfixture.InstallGH(t, "nitecon/amux", page, packagingEndpoint(sha))
			t.Setenv("GATEWAY_API_KEY", "integration-test-key")
			t.Setenv("AMUX_INTERNAL_MANAGED_MCP", "1")
			if err := config.SaveClient(filepath.Join(os.Getenv("HOME"), ".amux", "config.yaml"), config.Client{GatewayEndpoint: client.Endpoint(), APIKeyEnv: "GATEWAY_API_KEY"}); err != nil {
				t.Fatal(err)
			}
			command := exec.CommandContext(ctx, binary, "--project", "scratch", "--directory", f.root, "--conversation", conversation.ID, "--session", origin.SessionID, "--instance", origin.InstanceID, "--provider", origin.Provider, "--os", origin.OS)
			command.Stderr = os.Stderr
			session, err := sdk.NewClient(&sdk.Implementation{Name: "ci-test", Version: "1"}, nil).Connect(ctx, &sdk.CommandTransport{Command: command}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "submit_work", Arguments: map[string]any{"task_id": task.ID, "message": "CI verification", "paths": []string{"task.txt"}, "resume_commit": sha}})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				t.Fatalf("submit_work: %+v", result.Content[0])
			}
			detail, err := store.Task(ctx, "scratch", task.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := "Packaging run: https://github.com/nitecon/amux/actions/runs/42"
			if !success {
				want = "Exact commit checks: https://github.com/nitecon/amux/commit/" + sha + "/checks"
			}
			found := false
			for _, c := range detail.Comments {
				if strings.Contains(c.Content, want) && strings.Contains(c.Content, sha) {
					t.Log(c.Content)
					found = true
				}
			}
			if !found || detail.Task.ReviewAction == nil || !strings.Contains(*detail.Task.ReviewAction, "If absent after five minutes") || f.git(t, f.remote, "rev-parse", branch) != sha {
				t.Fatal("missing exact-commit packaging receipt or review guidance")
			}
		})
	}
}
