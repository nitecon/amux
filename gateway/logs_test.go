package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func TestLogRequestsRecordsStatusLevelAndReason(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		level  string
		reason string
		code   string
	}{
		{name: "served request is a debug event", status: http.StatusOK, body: `{"ok":true}`, level: "debug"},
		{name: "refused request is a warning with its reason and code", status: http.StatusConflict, body: `{"code":"agent_instance_retired","error":"worker execution has been superseded"}`, level: "warn", reason: "worker execution has been superseded", code: "agent_instance_retired"},
		{name: "server failure is an error", status: http.StatusInternalServerError, body: `{"error":"target registration operation failed"}`, level: "error", reason: "target registration operation failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			previous := log.Logger
			log.Logger = zerolog.New(&out)
			defer func() { log.Logger = previous }()
			handler := logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.body))
			}))
			request := httptest.NewRequest("POST", "/v1/projects/amux/task-targets?x=1", nil)
			request.Header.Set("X-Agent-Session-Id", "session-1")
			handler.ServeHTTP(httptest.NewRecorder(), request)
			var got struct {
				Level, Method, Path, Session, Reason, Code string
				Status                                     int
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("log event %q: %v", out.String(), err)
			}
			want := got
			want.Level, want.Method, want.Path, want.Session, want.Reason, want.Code, want.Status = tt.level, "POST", "/v1/projects/amux/task-targets", "session-1", tt.reason, tt.code, tt.status
			if got != want {
				t.Errorf("logRequests(%d)\n Recv: %#v\n Want %#v", tt.status, got, want)
			}
		})
	}
}

func TestLogTailReturnsNewestMatchingLinesOldestFirst(t *testing.T) {
	tests := []struct {
		name     string
		size     int
		written  []string
		limit    int
		contains string
		want     []string
	}{
		{name: "newest lines within the limit", size: 5, written: []string{"a", "b", "c"}, limit: 2, want: []string{"b", "c"}},
		{name: "old lines fall out of a full buffer", size: 2, written: []string{"a", "b", "c"}, limit: 5, want: []string{"b", "c"}},
		{name: "filter keeps matching lines only", size: 5, written: []string{"task 1", "other", "task 2"}, limit: 5, contains: "task", want: []string{"task 1", "task 2"}},
		{name: "empty buffer", size: 3, limit: 5, want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tail := &logTail{lines: make([]string, tt.size)}
			for _, line := range tt.written {
				tail.Write([]byte(line + "\n"))
			}
			if got := tail.tail(tt.limit, tt.contains); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("tail(%d, %q)\n Recv: %#v\n Want %#v", tt.limit, tt.contains, got, tt.want)
			}
		})
	}
}
