package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// recentLogLines is how many server log lines stay available to the logs route.
const recentLogLines = 5000

// logTail keeps the newest server log lines in memory, as JSON, for agents and
// operators that cannot read the service journal.
type logTail struct {
	mu    sync.Mutex
	lines []string
	next  int
	full  bool
}

var recentLogs = &logTail{lines: make([]string, recentLogLines)}

// Write stores one log event. zerolog writes one complete event per call.
func (t *logTail) Write(event []byte) (int, error) {
	line := strings.TrimRight(string(event), "\n")
	t.mu.Lock()
	t.lines[t.next] = line
	t.next = (t.next + 1) % len(t.lines)
	t.full = t.full || t.next == 0
	t.mu.Unlock()
	return len(event), nil
}

// tail returns up to limit of the newest lines that contain the text, oldest first.
func (t *logTail) tail(limit int, contains string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	count := t.next
	if t.full {
		count = len(t.lines)
	}
	matched := make([]string, 0, min(limit, count))
	for i := 1; i <= count && len(matched) < limit; i++ {
		line := t.lines[(t.next-i+len(t.lines))%len(t.lines)]
		if contains == "" || strings.Contains(line, contains) {
			matched = append(matched, line)
		}
	}
	for i, j := 0, len(matched)-1; i < j; i, j = i+1, j-1 {
		matched[i], matched[j] = matched[j], matched[i]
	}
	return matched
}

// keepRecentLogs sends every server log event to the console and to the
// in-memory tail the logs route serves.
func keepRecentLogs(console io.Writer) {
	log.Logger = log.Output(zerolog.MultiLevelWriter(zerolog.ConsoleWriter{Out: console}, recentLogs))
}

func (a *Gateway) registerLogRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/gateway-logs", func(w http.ResponseWriter, r *http.Request) {
		limit := 200
		if raw := r.URL.Query().Get("lines"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > 1000 {
				writeError(w, http.StatusBadRequest, "lines must be from 1 through 1000")
				return
			}
			limit = parsed
		}
		writeJSON(w, map[string][]string{"lines": recentLogs.tail(limit, r.URL.Query().Get("contains"))})
	})
}

// requestRecord observes one response: its status, its size and, for a refused
// request, the start of the answer that names the reason.
type requestRecord struct {
	http.ResponseWriter
	status int
	bytes  int
	reason bytes.Buffer
}

func (r *requestRecord) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *requestRecord) Write(body []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.status >= 400 && r.reason.Len() < 1024 {
		r.reason.Write(body[:min(len(body), 1024-r.reason.Len())])
	}
	n, err := r.ResponseWriter.Write(body)
	r.bytes += n
	return n, err
}

// Flush, Hijack and Unwrap keep streams and WebSocket upgrades working.
func (r *requestRecord) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (r *requestRecord) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(r.ResponseWriter).Hijack()
}

func (r *requestRecord) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// logRequests records every request the server answers. A server failure is an
// error, a refused request a warning that names the reason the client was
// given, and a served request a debug event.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		record := &requestRecord{ResponseWriter: w}
		next.ServeHTTP(record, r)
		if record.status == 0 {
			record.status = http.StatusOK
		}
		event := log.Debug()
		switch {
		case record.status >= 500:
			event = log.Error()
		case record.status >= 400:
			event = log.Warn()
		}
		event = event.Str("method", r.Method).Str("path", r.URL.Path).Int("status", record.status).
			Int("bytes", record.bytes).Dur("duration", time.Since(started)).Str("remote", r.RemoteAddr)
		for header, field := range map[string]string{"X-Agent-Session-Id": "session", "X-Agent-Instance-Id": "instance", "X-Agent-Provider": "provider", "X-Agent-Hostname": "hostname"} {
			if value := r.Header.Get(header); value != "" {
				event = event.Str(field, value)
			}
		}
		if record.status >= 400 {
			var answer struct {
				Error string `json:"error"`
				Code  string `json:"code"`
			}
			if json.Unmarshal(record.reason.Bytes(), &answer) == nil {
				if answer.Error != "" {
					event = event.Str("reason", answer.Error)
				}
				if answer.Code != "" {
					event = event.Str("code", answer.Code)
				}
			}
		}
		event.Msg("request")
	})
}
