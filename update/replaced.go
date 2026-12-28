package update

import (
	"context"
	"os"
	"time"
)

// WaitReplaced blocks until a different file has taken the place of executable
// and reports true, or reports false when ctx ends first. A long-running
// process uses it to stop once an update installs a new binary, so that its
// supervisor starts the new version. The replacement must be seen on two
// consecutive checks, so an install that is rolled back does not count.
func WaitReplaced(ctx context.Context, executable string, interval time.Duration) bool {
	running, err := os.Stat(executable)
	if err != nil {
		return false
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	seen := 0
	for {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
		current, err := os.Stat(executable)
		if err != nil || os.SameFile(running, current) {
			seen = 0
			continue
		}
		if seen++; seen == 2 {
			return true
		}
	}
}
