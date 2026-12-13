package worksubmission

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

func requiresPackaging(repository, branch string) bool {
	return strings.EqualFold(repository, "github.com/nitecon/amux") && strings.HasPrefix(branch, "amux/")
}

// GitHub can acknowledge the push before Actions indexes its run.
func packagingRun(ctx context.Context, root, sha, branch string) (CIRun, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		runs, err := readRepositoryCI(ctx, root, "nitecon/amux", sha)
		if err != nil && !errors.Is(err, errNoCIRuns) {
			return CIRun{}, err
		}
		var latest CIRun
		for _, run := range runs {
			if run.workflowPath == ".github/workflows/go-packaging.yml" && run.headBranch == branch && string(run.Event) == `"push"` && run.ID > latest.ID {
				latest = run
			}
		}
		if latest.ID != 0 {
			return latest, nil
		}
		select {
		case <-ctx.Done():
			return CIRun{}, fmt.Errorf("packaging push run unavailable for %s on %s: %w", sha, branch, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

func packagingURL(run CIRun) string {
	return fmt.Sprintf("https://github.com/nitecon/amux/actions/runs/%d", run.ID)
}

var errPackagingPending = errors.New("packaging still running; monitor the run then retry integration")

func requireSuccessfulPackaging(ctx context.Context, root, sha, branch string) error {
	run, err := packagingRun(ctx, root, sha, branch)
	if err != nil {
		return err
	}
	if run.Status != "completed" {
		return fmt.Errorf("%w: %s (%s)", errPackagingPending, packagingURL(run), sha)
	}
	if string(run.Conclusion) != `"success"` {
		return fmt.Errorf("packaging for %s is %s (%s): %s", sha, run.Status, run.Conclusion, packagingURL(run))
	}
	return nil
}
