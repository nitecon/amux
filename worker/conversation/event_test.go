package conversation

import "testing"

func TestIsWorkerLifecycle(t *testing.T) {
	tests := []struct {
		name  string
		event Event
		want  bool
	}{
		{"starting", Event{Kind: "state", Status: "worker_starting"}, true},
		{"connected", Event{Kind: "state", Status: "worker_connected"}, true},
		{"disconnected", Event{Kind: "state", Status: "worker_disconnected"}, true},
		{"stopped", Event{Kind: "state", Status: "worker_stopped"}, true},
		{"worker failure", Event{Kind: "local_error", Status: "worker_failed"}, true},
		{"unclassified error", Event{Kind: "local_error"}, false},
		{"failure with state kind", Event{Kind: "state", Status: "worker_failed"}, false},
		{"startup with ordinary kind", Event{Kind: "text_delta", Status: "worker_starting"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsWorkerLifecycle(tt.event); got != tt.want {
				t.Errorf("IsWorkerLifecycle(%+v)\n Recv: %v\n Want: %v", tt.event, got, tt.want)
			}
		})
	}
}
