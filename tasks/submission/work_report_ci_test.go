package submission

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/nitecon/amux/testfixture"
)

const reportCITestSHA = "0123456789abcdef0123456789abcdef01234567"

func TestMain(m *testing.M) {
	testfixture.RunGH()
	os.Exit(m.Run())
}

func installReportCIGH(t *testing.T, pages string) string {
	t.Helper()
	return testfixture.InstallGH(t, "owner/repo", pages, "repos/owner/repo/actions/runs?head_sha="+reportCITestSHA+"&per_page=100")
}

func TestReadReportCIPaginatesExactSHAAndPreservesAttemptsAndConclusions(t *testing.T) {
	requireIntegration(t)
	first := `{"workflow_runs":[{"id":21,"run_attempt":3,"head_sha":"` + reportCITestSHA + `","name":"CI","event":"push","status":"completed","conclusion":"failure","html_url":"https://example.invalid/run/21"}]}`
	second := `{"workflow_runs":[{"id":22,"run_attempt":1,"head_sha":"` + reportCITestSHA + `","name":"CI","event":"push","status":"in_progress","conclusion":null,"html_url":"https://example.invalid/run/22"}]}`
	logPath := installReportCIGH(t, first+"\n"+second+"\n")
	runs, err := ReadReportCI(context.Background(), t.TempDir(), reportCITestSHA)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].ID != 21 || runs[0].Attempt != 3 || runs[0].HeadSHA != reportCITestSHA || string(runs[0].Conclusion) != `"failure"` || string(runs[1].Conclusion) != "null" {
		t.Fatalf("CI receipt = %+v", runs)
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "repo view --json nameWithOwner") || !strings.Contains(string(calls), "api --paginate --method GET repos/owner/repo/actions/runs?head_sha="+reportCITestSHA+"&per_page=100") {
		t.Fatalf("unexpected gh invocations: %s", calls)
	}
}

func TestDecodeCIRunPages(t *testing.T) {
	valid := `{"id":1,"run_attempt":1,"head_sha":"` + reportCITestSHA + `","status":"completed","conclusion":"success"}`
	inProgress := `{"id":2,"run_attempt":3,"head_sha":"` + reportCITestSHA + `","status":"in_progress","conclusion":null}`
	for _, tc := range []struct {
		name, pages string
		wantRuns    int
		wantError   bool
	}{
		{name: "multiple pages", pages: `{"workflow_runs":[` + valid + `]}` + "\n" + `{"workflow_runs":[` + inProgress + `]}`, wantRuns: 2},
		{name: "empty receipt", pages: `{"workflow_runs":[]}`},
		{name: "missing workflow_runs", pages: `{}`, wantError: true},
		{name: "unrelated SHA", pages: `{"workflow_runs":[{"id":1,"run_attempt":1,"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","status":"completed","conclusion":"success"}]}`, wantError: true},
		{name: "missing attempt", pages: `{"workflow_runs":[{"id":1,"head_sha":"` + reportCITestSHA + `","status":"completed","conclusion":"success"}]}`, wantError: true},
		{name: "missing completed conclusion", pages: `{"workflow_runs":[{"id":1,"run_attempt":1,"head_sha":"` + reportCITestSHA + `","status":"completed"}]}`, wantError: true},
		{name: "invalid JSON", pages: `not json`, wantError: true},
		{name: "malformed later page", pages: `{"workflow_runs":[` + valid + `]}` + "\n{broken", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs, err := decodeCIRuns(strings.NewReader(tc.pages), reportCITestSHA)
			if (err != nil) != tc.wantError || len(runs) != tc.wantRuns {
				t.Fatalf("decodeCIRuns\n Recv: %+v, %v\n Want: %d runs, error=%t", runs, err, tc.wantRuns, tc.wantError)
			}
			if len(runs) == 2 && (runs[0].ID != 1 || string(runs[0].Conclusion) != `"success"` || runs[1].Attempt != 3 || string(runs[1].Conclusion) != "null") {
				t.Errorf("CI receipts did not retain the attempts and conclusions: %+v", runs)
			}
		})
	}
}

func TestReadReportCIRejectsInvalidInputsBeforeGitHubReads(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	for _, tc := range []struct{ name, root, sha, wantError string }{
		{name: "empty SHA", root: root, wantError: "full 40- or 64-digit commit SHA"},
		{name: "empty root", sha: reportCITestSHA, wantError: "checkout root"},
		{name: "symbolic ref", root: root, sha: "HEAD", wantError: "full 40- or 64-digit commit SHA"},
		{name: "nonhex SHA", root: root, sha: strings.Repeat("g", 40), wantError: "full 40- or 64-digit commit SHA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadReportCI(t.Context(), tc.root, tc.sha)
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Errorf("ReadReportCI\n Recv: %v\n Want: error containing %q", err, tc.wantError)
			}
		})
	}
}
