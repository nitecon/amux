package worksubmission

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"

	"github.com/nitecon/amux/hidewindow"
	"github.com/nitecon/amux/storage"
)

type integrationPullRequest struct {
	URL               string `json:"url"`
	State             string `json:"state"`
	HeadRefOID        string `json:"headRefOid"`
	IsCrossRepository bool   `json:"isCrossRepository"`
	MergeCommit       *struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
}

// integratePullRequest verifies or opens the pull request for head. A verified
// target merge is published on its own branch, because the task branch stays at
// the approved submission.
func (r *repo) integratePullRequest(ctx context.Context, repository string, submission storage.TaskSubmission, head string, open bool) (string, error) {
	branch := submission.Branch
	if head != submission.Commit {
		branch += "-integration"
		if open {
			if _, err := r.git(ctx, "push", "--", submission.Remote, head+":refs/heads/"+branch); err != nil {
				return "", fmt.Errorf("publish verified merge %s for the pull request: %w", head, err)
			}
		}
	}
	cmd := exec.CommandContext(ctx, "gh", "pr", "list", "--repo="+repository,
		"--base="+submission.Target, "--head="+branch, "--state=all",
		"--json=url,state,headRefOid,isCrossRepository,mergeCommit")
	hidewindow.Apply(cmd)
	cmd.Dir = r.root
	cmd.Env = append(cleanEnv(), "GH_PROMPT_DISABLED=1")
	cmd.Stderr = io.Discard
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("could not inspect pull requests for protected branch %s: %w", submission.Target, err)
	}
	var requests []integrationPullRequest
	if err := json.Unmarshal(output.Bytes(), &requests); err != nil {
		return "", fmt.Errorf("decode pull request verification: %w", err)
	}
	for _, request := range requests {
		if request.IsCrossRepository || request.HeadRefOID != head {
			continue
		}
		switch request.State {
		case "MERGED":
			if request.MergeCommit == nil || !fullCommitID.MatchString(request.MergeCommit.OID) {
				return "", fmt.Errorf("merged pull request %s has no verifiable merge commit", request.URL)
			}
			if err := r.verifyPublished(ctx, submission.Remote, submission.Target, request.MergeCommit.OID, false); err != nil {
				return "", err
			}
			return request.MergeCommit.OID, nil
		case "OPEN":
			return "", fmt.Errorf("pull request %s is waiting to merge", request.URL)
		}
	}
	if !open {
		return "", nil
	}
	message := "Integrate task branch " + submission.Branch
	reference, err := OpenGitHubPullRequest(ctx, PullRequest{
		Root: r.root, Repository: repository, Head: branch, Base: submission.Target, Title: message,
		Body: fmt.Sprintf("Approved submission: %s", submission.Commit),
	})
	if err != nil {
		return "", err
	}
	return "", fmt.Errorf("pull request %s is waiting to merge", reference)
}
