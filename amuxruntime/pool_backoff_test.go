package amuxruntime

import (
	"errors"
	"testing"
	"time"
)

func TestPoolBackoffAfterRepeatedIdenticalFailures(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var b poolBackoff
	failure := errors.New("worker pool slot s: Claude turn failed (session x, status success): Prompt is too long")
	for i := 1; i < poolFailureThreshold; i++ {
		if delay := b.record(failure, now); delay != 0 || b.waiting(now) {
			t.Fatalf("failure %d delayed restart by %s", i, delay)
		}
	}
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, poolBackoffMax, poolBackoffMax}
	for i, expected := range want {
		if delay := b.record(failure, now); delay != expected {
			t.Fatalf("repeat %d delay = %s, want %s", i, delay, expected)
		}
		if !b.waiting(now) || b.waiting(now.Add(expected)) {
			t.Fatalf("repeat %d waiting window does not match %s", i, expected)
		}
	}
	if delay := b.record(errors.New("a different failure"), now); delay != 0 || b.waiting(now) {
		t.Fatalf("a new failure kept the backoff: %s", delay)
	}
	for range poolFailureThreshold {
		b.record(failure, now)
	}
	if delay := b.record(nil, now); delay != 0 || b.waiting(now) || b.repeats != 0 {
		t.Fatalf("clean exit did not reset backoff: %+v", b)
	}
	var missing *poolBackoff
	if missing.waiting(now) {
		t.Fatal("unknown pool must not wait")
	}
}
