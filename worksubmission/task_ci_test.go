package worksubmission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/testfixture"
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
			testfixture.InstallGH(t, "nitecon/amux", pages, "repos/nitecon/amux/actions/runs?head_sha="+reportCITestSHA+"&per_page=100")
			err := requireSuccessfulPackaging(context.Background(), t.TempDir(), reportCITestSHA, branch)
			if (err == nil) != tc.success || errors.Is(err, errPackagingPending) != tc.pending {
				t.Fatalf("unexpected packaging result: %v", err)
			}
		})
	}
}

func TestPackagingAbsentRunExplainsResubmit(t *testing.T) {
	const branch = "amux/test"
	testfixture.InstallGH(t, "nitecon/amux", `{"workflow_runs":[]}`, packagingEndpoint(reportCITestSHA))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := requireSuccessfulPackaging(ctx, t.TempDir(), reportCITestSHA, branch)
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
