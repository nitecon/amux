package amuxruntime

import "time"

const (
	// poolFailureThreshold is how many identical consecutive pool failures
	// restart at the normal reconcile pace before backoff starts.
	poolFailureThreshold = 3
	poolBackoffBase      = time.Minute
	poolBackoffMax       = 15 * time.Minute
)

// poolBackoff delays restarting a project pool that keeps stopping with the
// same error. While it waits the pool is not running, so its slots publish no
// presence and assignment skips them.
type poolBackoff struct {
	last    string
	repeats int
	until   time.Time
}

// record notes a pool exit and returns the restart delay, zero for none.
func (b *poolBackoff) record(err error, now time.Time) time.Duration {
	if err == nil {
		*b = poolBackoff{}
		return 0
	}
	if err.Error() == b.last {
		b.repeats++
	} else {
		b.last, b.repeats = err.Error(), 1
	}
	b.until = time.Time{}
	if b.repeats < poolFailureThreshold {
		return 0
	}
	delay := min(poolBackoffBase<<min(b.repeats-poolFailureThreshold, 4), poolBackoffMax)
	b.until = now.Add(delay)
	return delay
}

// waiting reports whether a restart must wait at now.
func (b *poolBackoff) waiting(now time.Time) bool {
	return b != nil && now.Before(b.until)
}
