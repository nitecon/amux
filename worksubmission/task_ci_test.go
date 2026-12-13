package worksubmission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/testfixture"
)

func TestPackagingAcceptsAnySuccessfulRunForTheCommit(t *testing.T) {
	const branch = "amux/test"
	const workflow = ".github/workflows/go-packaging.yml"
	record := func(id, event, ref, path, status, conclusion string) string {
		return `{"id":` + id + `,"run_attempt":1,"head_sha":"` + reportCITestSHA + `","path":"` + path + `","head_branch":"` + ref + `","event":"` + event + `","status":"` + status + `","conclusion":"` + conclusion + `"}`
	}
	for _, tc := range []struct {
		name             string
		runs             []string
		success, pending bool
	}{
		{"push success", []string{record("1", "push", branch, workflow, "completed", "success")}, true, false},
		// A manual dispatch of the same commit counts, whatever its branch.
		{"dispatch success", []string{record("2", "workflow_dispatch", "main", workflow, "completed", "success")}, true, false},
		{"success beats later failure", []string{record("3", "push", branch, workflow, "completed", "failure"), record("2", "workflow_dispatch", branch, workflow, "completed", "success")}, true, false},
		{"failure", []string{record("2", "push", branch, workflow, "completed", "failure"), record("1", "push", branch, workflow, "completed", "cancelled")}, false, false},
		{"pending", []string{record("2", "workflow_dispatch", branch, workflow, "in_progress", ""), record("1", "push", branch, workflow, "completed", "failure")}, false, true},
		{"other workflow ignored", []string{record("5", "push", branch, "other.yml", "completed", "success"), record("1", "push", branch, workflow, "completed", "failure")}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testfixture.InstallGH(t, "nitecon/amux", `{"workflow_runs":[`+strings.Join(tc.runs, ",")+`]}`, "repos/nitecon/amux/actions/runs?head_sha="+reportCITestSHA+"&per_page=100")
			err := requireSuccessfulPackaging(context.Background(), t.TempDir(), reportCITestSHA, branch)
			if (err == nil) != tc.success || errors.Is(err, errPackagingPending) != tc.pending {
				t.Fatalf("unexpected packaging result: %v", err)
			}
		})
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
	// The approved commit failed CI; only the candidate that merges main is judged.
	testfixture.InstallGH(t, "nitecon/amux", strings.Replace(packagingPage(s.Commit, s.Branch, "completed"), `"success"`, `"failure"`, 1), packagingEndpoint(s.Commit))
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
