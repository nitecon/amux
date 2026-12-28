// Package submission holds the local work and tool approval preferences.
package submission

import "fmt"

type Mode string

const (
	CommitAndPush   Mode = "commit_and_push"
	PullRequestMode Mode = "pull_request"
)

type Preferences struct {
	Mode         Mode   `json:"mode"`
	BranchPrefix string `json:"branch_prefix"`
}

func DefaultPreferences() Preferences { return Preferences{Mode: CommitAndPush, BranchPrefix: "amux/"} }

func validateMode(m Mode) error {
	if m != CommitAndPush && m != PullRequestMode {
		return fmt.Errorf("unknown work submission mode %q", m)
	}
	return nil
}
