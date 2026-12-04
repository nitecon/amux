package worktrees

import (
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestPressureReachedAtTwiceSlots(t *testing.T) {
	if pressureReached(1, 1) {
		t.Fatal("pressure fired below the two-times-slots threshold")
	}
	if !pressureReached(2, 1) {
		t.Fatal("pressure did not fire at exactly twice the slots")
	}
}

func TestBranchRetirementUsesCompletedSourceRecord(t *testing.T) {
	source := storage.Task{Status: "done", MergedCommit: strings.Repeat("a", 40), Submission: &storage.TaskSubmission{Commit: strings.Repeat("b", 40), Branch: "amux/11111111-1111-4111-8111-111111111111"}}
	if source.IntegrationEvaluation || !eligibleForBranchRetirement(source) {
		t.Fatal("completed source task with recorded integration was gated on evaluator identity")
	}
	evaluator := storage.Task{Status: "done", IntegrationEvaluation: true}
	if eligibleForBranchRetirement(evaluator) {
		t.Fatal("evaluator task without the source merge record was eligible for branch retirement")
	}
}
