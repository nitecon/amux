package worksubmission

import (
	"context"
	"errors"
	"testing"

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
