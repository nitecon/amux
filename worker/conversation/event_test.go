package conversation

import "testing"

func TestIsWorkerLifecycle(t *testing.T) {
	for _, tc := range []struct {
		event Event
		want  bool
	}{
		{Event{Kind: "state", Status: "worker_starting"}, true},
		{Event{Kind: "state", Status: "worker_connected"}, true},
		{Event{Kind: "state", Status: "worker_disconnected"}, true},
		{Event{Kind: "state", Status: "worker_stopped"}, true},
		{Event{Kind: "local_error", Status: "worker_failed"}, true},
		{Event{Kind: "local_error"}, false},
		{Event{Kind: "state", Status: "worker_failed"}, false},
		{Event{Kind: "text_delta", Status: "worker_starting"}, false},
	} {
		if got := IsWorkerLifecycle(tc.event); got != tc.want {
			t.Errorf("IsWorkerLifecycle(%+v) = %v", tc.event, got)
		}
	}
}
