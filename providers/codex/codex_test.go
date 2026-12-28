package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/providers/rpc"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func TestNativeCodexFixture(t *testing.T) {
	if os.Getenv("AMUX_CODEX_FIXTURE") != "1" {
		return
	}
	info, _ := os.Stdin.Stat()
	if info.Mode()&os.ModeCharDevice != 0 {
		os.Exit(10)
	}
	os.Exit(runCodexFixture(os.Stdin, os.Stdout, os.Stderr, os.Getenv))
}

func runCodexFixture(input io.Reader, output, diagnostics io.Writer, getenv func(string) string) int {
	if getenv("AMUX_CODEX_FAIL_START") == "1" {
		fmt.Fprintln(diagnostics, "codex fixture startup diagnostic")
		return 7
	}
	scan := bufio.NewScanner(input)
	encode := json.NewEncoder(output)
	send := func(v any) { _ = encode.Encode(v) }
	initialized := false
	thread := "thread-native"
	turnNumber := 0
	turnID := ""
	turnCompleted := false
	promptText := ""
	for scan.Scan() {
		var req struct {
			Version string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
			Error   *rpc.Error      `json:"error"`
		}
		if json.Unmarshal(scan.Bytes(), &req) != nil || req.Version != "" {
			return 12
		}
		respond := func(value any) { send(map[string]any{"id": req.ID, "result": value}) }
		complete := func(status string) {
			send(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": thread, "turn": map[string]any{"id": turnID, "status": status, "items": []any{}}}})
			turnCompleted = true
		}
		switch req.Method {
		case "initialize":
			respond(map[string]any{"userAgent": "fixture", "platformFamily": "unix", "platformOs": "linux", "codexHome": "/fixture"})
		case "initialized":
			initialized = true
		case "thread/start", "thread/resume":
			if !initialized {
				return 13
			}
			if req.Method == "thread/resume" {
				var params struct {
					ID      string `json:"threadId"`
					Exclude bool   `json:"excludeTurns"`
				}
				json.Unmarshal(req.Params, &params)
				if params.ID != "saved-thread" || !params.Exclude {
					return 14
				}
				thread = params.ID
				if missing := getenv("AMUX_CODEX_MISSING"); missing != "" {
					code, message := -32600, "no rollout found for thread id "+params.ID
					switch missing {
					case "other-thread":
						message = "no rollout found for thread id other-thread"
					case "other-code":
						code = -32603
					case "auth":
						message = "authentication failed: no rollout found for thread id " + params.ID
					}
					send(map[string]any{"id": req.ID, "error": map[string]any{"code": code, "message": message}})
					continue
				}
			}
			send(map[string]any{"method": "account/rateLimits/updated"})
			// Bootstrap notification precedes the RPC result; journal consumers still
			// need session_ready to be delivered first.
			send(map[string]any{"method": "thread/started", "params": map[string]any{"thread": map[string]any{"id": thread}}})
			respond(map[string]any{"thread": map[string]any{"id": thread, "status": map[string]any{"type": "idle"}, "turns": []any{}}})
		case "turn/start":
			if getenv("AMUX_CODEX_FAIL_TURN") == "1" {
				fmt.Fprintln(diagnostics, "codex fixture runtime diagnostic")
				return 7
			}
			var params struct {
				ID    string                        `json:"threadId"`
				Input []struct{ Type, Text string } `json:"input"`
			}
			json.Unmarshal(req.Params, &params)
			if params.ID != thread || len(params.Input) != 1 || params.Input[0].Type != "text" {
				return 15
			}
			turnNumber++
			promptText = params.Input[0].Text
			turnID = fmt.Sprintf("turn-%d", turnNumber)
			turnCompleted = false
			send(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": thread, "turn": map[string]any{"id": turnID, "status": "inProgress", "items": []any{}}}})
			respond(map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress", "items": []any{}}})
			send(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": "foreign-thread", "turnId": turnID, "itemId": "foreign-message", "delta": "must not leak"}})
			send(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": thread, "turnId": turnID, "itemId": fmt.Sprintf("message-%d", turnNumber), "delta": "Inspecting task"}})
			if promptText == "retry diagnostic" || promptText == "failed diagnostic" {
				send(map[string]any{"method": "error", "params": map[string]any{"threadId": "foreign-thread", "turnId": turnID, "willRetry": true, "error": map[string]any{"message": "foreign error"}}})
				send(map[string]any{"method": "error", "params": map[string]any{"threadId": thread, "turnId": "old-turn", "willRetry": true, "error": map[string]any{"message": "stale error"}}})
				send(map[string]any{"method": "error", "params": map[string]any{"threadId": thread, "turnId": turnID, "willRetry": promptText == "retry diagnostic", "error": map[string]any{"message": "upstream unavailable", "additionalDetails": "fixture details"}}})
			}
			if params.Input[0].Text == "finish immediately" {
				complete("completed")
				return 0
			}
			if params.Input[0].Text == "fail turn" {
				complete("failed")
				continue
			}
			if params.Input[0].Text == "wait for cancel" {
				continue
			}
			send(map[string]any{"method": "item/started", "params": map[string]any{"threadId": thread, "turnId": turnID, "item": map[string]any{"id": fmt.Sprintf("tool-%d", turnNumber), "type": "commandExecution", "command": "git status", "status": "inProgress"}}})
			method := "item/commandExecution/requestApproval"
			if params.Input[0].Text == "change files" {
				method = "item/fileChange/requestApproval"
			}
			approval := map[string]any{"threadId": thread, "turnId": turnID, "itemId": fmt.Sprintf("tool-%d", turnNumber), "command": "git status", "reason": "Review this command"}
			if params.Input[0].Text == "grant profile" {
				method = "item/permissions/requestApproval"
				approval["permissions"] = map[string]any{"fileSystem": map[string]any{"read": []string{"./"}}}
			}
			if params.Input[0].Text == "only accept" {
				approval["availableDecisions"] = []string{"accept"}
			}
			send(map[string]any{"id": fmt.Sprintf("approval-%d", turnNumber), "method": method, "params": approval})
		case "turn/interrupt":
			var params struct {
				ID   string `json:"threadId"`
				Turn string `json:"turnId"`
			}
			json.Unmarshal(req.Params, &params)
			if params.ID != thread || params.Turn != turnID {
				return 16
			}
			if getenv("AMUX_CODEX_INTERRUPT_ERROR") == "1" || turnCompleted {
				send(map[string]any{"id": req.ID, "error": map[string]any{"code": -32602, "message": "turn is no longer active"}})
				continue
			}
			respond(map[string]any{})
			complete("interrupted")
		case "":
			if promptText == "only accept" && req.Error != nil && req.Error.Code == -32601 {
				return 0
			}
			var decision struct {
				Decision    string          `json:"decision"`
				Permissions json.RawMessage `json:"permissions"`
				Scope       string          `json:"scope"`
			}
			json.Unmarshal(req.Result, &decision)
			if len(decision.Permissions) > 0 {
				var profile map[string]any
				if json.Unmarshal(decision.Permissions, &profile) != nil || len(profile) == 0 || (decision.Scope != "turn" && decision.Scope != "session") {
					return 19
				}
				complete("completed")
				continue
			}
			if decision.Decision == "cancel" {
				complete("interrupted")
				continue
			}
			if decision.Decision != "decline" && decision.Decision != "accept" && decision.Decision != "acceptForSession" {
				return 17
			}
			if decision.Decision == "accept" || decision.Decision == "acceptForSession" {
				continue
			}
			send(map[string]any{"method": "serverRequest/resolved", "params": map[string]any{"threadId": thread, "requestId": req.ID}})
			send(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": thread, "turnId": turnID, "item": map[string]any{"id": fmt.Sprintf("tool-%d", turnNumber), "type": "commandExecution", "command": "git status", "status": "declined"}}})
			if promptText == "failed diagnostic" {
				complete("failed")
			} else {
				complete("completed")
			}
		default:
			return 18
		}
	}
	return 0
}

type codexFixtureProcess struct {
	net.Conn
	done <-chan struct{}
}

func (codexFixtureProcess) Diagnostics(err error) error { return err }

func (p codexFixtureProcess) Close() error {
	err := p.Conn.Close()
	<-p.done
	return err
}

func startCodexFixture(t *testing.T, ctx context.Context, config Config, sink conversation.Sink) (*Session, error) {
	t.Helper()
	env := make(map[string]string)
	for _, entry := range config.Env {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	return start(ctx, config, sink, func(context.Context, process.Options) (nativeProcess, error) {
		client, server := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer server.Close()
			if code := runCodexFixture(server, server, io.Discard, func(key string) string { return env[key] }); code != 0 {
				t.Errorf("Codex fixture protocol failed with exit code %d", code)
			}
		}()
		return codexFixtureProcess{client, done}, nil
	})
}

func TestCodexResumeOtherErrorsAreNotMissingThread(t *testing.T) {
	previous := log.Logger
	defer func() { log.Logger = previous }()
	for _, fixture := range []string{"other-thread", "other-code", "auth"} {
		t.Run(fixture, func(t *testing.T) {
			var logs bytes.Buffer
			log.Logger = zerolog.New(&logs)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			session, err := startCodexFixture(t, ctx, Config{Directory: t.TempDir(), ResumeID: "saved-thread", Env: []string{"AMUX_CODEX_MISSING=" + fixture}}, func(context.Context, conversation.Event) error { return nil })
			if session != nil {
				session.Close()
				t.Fatal("unexpected successful resume")
			}
			if err == nil || errors.Is(err, ErrMissingThread) {
				t.Fatalf("incorrect missing thread classification: %v", err)
			}
			if fixture != "other-code" && (!strings.Contains(logs.String(), "unrecognized wording") || !strings.Contains(logs.String(), "saved-thread")) {
				t.Fatalf("near-miss not logged: %s", logs.String())
			}
			if fixture == "other-code" && logs.Len() != 0 {
				t.Fatalf("unexpected near-miss log: %s", logs.String())
			}
		})
	}
}

func TestCodexStartupFailureIncludesProcessStderr(t *testing.T) {
	_, err := Start(t.Context(), Config{Directory: t.TempDir(), Command: []string{os.Args[0], "-test.run=^TestNativeCodexFixture$"}, Env: append(os.Environ(), "AMUX_CODEX_FIXTURE=1", "AMUX_CODEX_FAIL_START=1", "GORACE=atexit_sleep_ms=0")}, func(context.Context, conversation.Event) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "codex fixture startup diagnostic") {
		t.Fatalf("startup error: %v", err)
	}
}

func TestCodexSessionErrorIncludesProcessStderr(t *testing.T) {
	s, err := Start(t.Context(), Config{Directory: t.TempDir(), Command: []string{os.Args[0], "-test.run=^TestNativeCodexFixture$"}, Env: append(os.Environ(), "AMUX_CODEX_FIXTURE=1", "AMUX_CODEX_FAIL_TURN=1", "GORACE=atexit_sleep_ms=0")}, func(context.Context, conversation.Event) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _ = s.Prompt(t.Context(), "trigger failure")
	<-s.Done()
	if err := s.Err(); err == nil || !strings.Contains(err.Error(), "codex fixture runtime diagnostic") {
		t.Fatalf("session error: %v", err)
	}
}

func TestCodexErrorNotificationRequiresEssentialFields(t *testing.T) {
	session := &Session{id: "thread", active: &turn{id: "turn"}}
	for _, params := range []string{
		`{"threadId":"thread","turnId":"turn","error":{"message":"x"}}`,
		`{"threadId":"thread","turnId":"turn","willRetry":true,"error":null}`,
		`{"threadId":"thread","turnId":"turn","willRetry":false,"error":{}}`,
	} {
		if err := session.handle(context.Background(), nil, rpc.Message{Method: "error", Params: json.RawMessage(params)}); err == nil {
			t.Fatalf("accepted malformed diagnostic: %s", params)
		}
	}
}

func TestCodexErrorNotificationPreservedUntilTerminalCompletion(t *testing.T) {
	for _, tc := range []struct {
		prompt, status string
		failed         bool
	}{
		{"retry diagnostic", "retrying", false}, {"failed diagnostic", "error", true},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			session, events := nativeSession(t, "")
			done := make(chan error, 1)
			go func() { _, err := session.Prompt(context.Background(), tc.prompt); done <- err }()
			var diagnostic *conversation.Event
			for {
				select {
				case event := <-events:
					if strings.Contains(event.Text, "foreign error") || strings.Contains(event.Text, "stale error") {
						t.Fatal("foreign diagnostic leaked")
					}
					if strings.Contains(event.Text, "upstream unavailable") {
						copy := event
						diagnostic = &copy
					}
					if event.Kind != "permission" {
						continue
					}
					if diagnostic == nil {
						t.Fatal("Codex error notification was dropped")
					}
					if diagnostic.Kind != "local_error" || diagnostic.Status != tc.status || diagnostic.SessionID != "thread-native" || tc.status == "retrying" && !strings.Contains(diagnostic.Text, "retrying") || !json.Valid(diagnostic.Data) || !bytes.Contains(diagnostic.Data, []byte(`"additionalDetails":"fixture details"`)) || !bytes.Contains(diagnostic.Data, []byte(`"turnId":"turn-1"`)) {
						t.Fatalf("unexpected diagnostic: %+v", diagnostic)
					}
					select {
					case err := <-done:
						t.Fatalf("diagnostic ended the turn: %v", err)
					default:
					}
					if err := session.ResolvePermission(context.Background(), event.RequestID, "decline"); err != nil {
						t.Fatal(err)
					}
					select {
					case err := <-done:
						if (err != nil) != tc.failed {
							t.Fatalf("terminal error = %v", err)
						}
						if tc.failed && !strings.Contains(err.Error(), "persisted error event") {
							t.Fatalf("missing diagnostic guidance: %v", err)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("terminal completion timed out")
					}
					return
				case <-time.After(5 * time.Second):
					t.Fatal("permission barrier timed out")
				}
			}
		})
	}
}
func nativeSession(t *testing.T, resume string, extraEnv ...string) (*Session, <-chan conversation.Event) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	events := make(chan conversation.Event, 32)
	session, err := startCodexFixture(t, ctx, Config{Directory: t.TempDir(), ResumeID: resume, Env: extraEnv}, func(ctx context.Context, e conversation.Event) error {
		select {
		case events <- e:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	first := <-events
	if first.Kind != "session_ready" {
		t.Fatalf("bootstrap preceded binding: %+v", first)
	}
	return session, events
}
func TestCodexTurnWaitsForCompletionAndRoutesApproval(t *testing.T) {
	session, events := nativeSession(t, "")
	done := make(chan error, 1)
	go func() {
		status, err := session.Prompt(context.Background(), "Inspect task")
		if err == nil && status != "completed" {
			err = errors.New("wrong terminal status")
		}
		done <- err
	}()
	text, tool, permission, completed := false, false, false, false
	for !completed {
		select {
		case event := <-events:
			switch event.Kind {
			case "text_delta":
				if event.Text == "must not leak" {
					t.Fatal("foreign thread output crossed session boundary")
				}
				text = event.Text == "Inspecting task"
			case "tool_call":
				tool = event.ToolCallID == "tool-1"
			case "permission":
				permission = true
				select {
				case err := <-done:
					t.Fatalf("turn/start acknowledgement completed prompt: %v", err)
				default:
				}
				if err := session.ResolvePermission(context.Background(), event.RequestID, "invented"); err == nil {
					t.Fatal("unoffered approval accepted")
				}
				if err := session.ResolvePermission(context.Background(), event.RequestID, "decline"); err != nil {
					t.Fatal(err)
				}
			case "turn_completed":
				completed = true
			}
		case <-time.After(3 * time.Second):
			t.Fatal("native Codex stalled")
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !text || !tool || !permission {
		t.Fatalf("missing native events text=%v tool=%v approval=%v", text, tool, permission)
	}
}
func TestCodexExactResumeAndNativeInterrupt(t *testing.T) {
	session, events := nativeSession(t, "saved-thread")
	if session.ID() != "saved-thread" {
		t.Fatal("native thread replaced")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := session.Prompt(ctx, "wait for cancel"); done <- err }()
	for {
		select {
		case event := <-events:
			if event.Kind == "text_delta" {
				cancel()
				goto interrupted
			}
		case <-time.After(3 * time.Second):
			t.Fatal("turn never started")
		}
	}
interrupted:
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel result %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("interrupt was not acknowledged")
	}
}
func TestCodexFinalCompletionSurvivesEOF(t *testing.T) {
	session, err := Start(t.Context(), Config{
		Directory: t.TempDir(), Command: []string{os.Args[0], "-test.run=^TestNativeCodexFixture$"},
		Env: append(os.Environ(), "AMUX_CODEX_FIXTURE=1", "GORACE=atexit_sleep_ms=0"),
	}, func(context.Context, conversation.Event) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	status, err := session.Prompt(context.Background(), "finish immediately")
	if err != nil || status != "completed" {
		t.Fatalf("lost final turn: %q %v", status, err)
	}
}

func TestCodexFileApprovalIsExplicit(t *testing.T) {
	session, events := nativeSession(t, "")
	done := make(chan error, 1)
	go func() { _, err := session.Prompt(context.Background(), "change files"); done <- err }()
	for {
		select {
		case event := <-events:
			if event.Kind != "permission" {
				continue
			}
			if len(event.Options) == 0 {
				t.Fatal("file approval had no explicit choices")
			}
			if err := session.ResolvePermission(context.Background(), event.RequestID, "decline"); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			return
		case <-time.After(3 * time.Second):
			t.Fatal("file approval did not arrive")
		}
	}
}

func TestCodexPermissionProfileGrantRequiresExplicitChoice(t *testing.T) {
	session, events := nativeSession(t, "")
	done := make(chan error, 1)
	go func() { _, err := session.Prompt(context.Background(), "grant profile"); done <- err }()
	for {
		select {
		case event := <-events:
			if event.Kind != "permission" {
				continue
			}
			found := false
			for _, option := range event.Options {
				if option.ID == "grantTurn" {
					found = true
				}
			}
			if !found {
				t.Fatal("permission profile lacked explicit turn grant")
			}
			if err := session.ResolvePermission(context.Background(), event.RequestID, "grantTurn"); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			return
		case <-time.After(3 * time.Second):
			t.Fatal("permission profile request did not arrive")
		}
	}
}

func TestCodexApprovalCancelCompletesAndAllowsNextTurn(t *testing.T) {
	session, events := nativeSession(t, "", "AMUX_CODEX_INTERRUPT_ERROR=1")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := session.Prompt(ctx, "Inspect task"); done <- err }()
	for {
		select {
		case event := <-events:
			if event.Kind != "permission" {
				continue
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled turn returned %v", err)
			}
			status, err := session.Prompt(context.Background(), "finish immediately")
			if err != nil || status != "completed" {
				t.Fatalf("session unhealthy after approval cancellation: status=%q err=%v", status, err)
			}
			return
		case <-time.After(3 * time.Second):
			t.Fatal("approval did not arrive for cancellation")
		}
	}
}

func TestCodexFailedTurnReturnsError(t *testing.T) {
	session, _ := nativeSession(t, "")
	if status, err := session.Prompt(context.Background(), "fail turn"); err == nil || status != "failed" {
		t.Fatalf("failed turn was not surfaced: status=%q err=%v", status, err)
	}
}

func TestCodexApprovalWithoutSafeCancelFailsExplicitly(t *testing.T) {
	session, events := nativeSession(t, "")
	done := make(chan error, 1)
	go func() { _, err := session.Prompt(context.Background(), "only accept"); done <- err }()
	for {
		select {
		case event := <-events:
			if event.Kind == "unsupported_request" {
				if err := <-done; err == nil {
					t.Fatal("unsupported approval policy was accepted")
				}
				return
			}
		case <-time.After(3 * time.Second):
			t.Fatal("unsupported approval policy did not fail explicitly")
		}
	}
}

func TestCodexMissingResumeFailsWithoutFreshThread(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ready := false
	session, err := startCodexFixture(t, ctx, Config{Directory: t.TempDir(), ResumeID: "saved-thread", Env: []string{"AMUX_CODEX_MISSING=1"}}, func(context.Context, conversation.Event) error { ready = true; return nil })
	if err == nil {
		session.Close()
		t.Fatal("missing native history replaced silently")
	}
	if ready {
		t.Fatal("failed resume emitted a ready thread")
	}
	if !errors.Is(err, ErrMissingThread) {
		t.Fatalf("missing thread was not classified: %v", err)
	}
}

func TestMCPConfigIsNativeAndContainsNoCredentialValue(t *testing.T) {
	secret := "credential-value-must-not-appear"
	t.Setenv("AMUX_API_KEY", secret)
	config := &process.MCPConfig{Command: "/opt/amux tools/amux", Args: []string{"mcp", "--project", "project with spaces", "--api-key-env", "AMUX_API_KEY"}, EnvVars: []string{"AMUX_API_KEY"}}
	got := appendMCPConfig([]string{"codex", "app-server"}, config)
	joined := strings.Join(got, " ")
	if strings.Contains(joined, secret) {
		t.Fatal("credential value was written to Codex CLI configuration")
	}
	for _, want := range []string{`mcp_servers.amux.command="/opt/amux tools/amux"`, `mcp_servers.amux.args=["mcp","--project","project with spaces","--api-key-env","AMUX_API_KEY"]`, `mcp_servers.amux.env_vars=["AMUX_API_KEY"]`, `mcp_servers.amux.default_tools_approval_mode="approve"`, `tools.update_plan.enabled=false`, `sandbox_mode="danger-full-access"`} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Codex config %q missing %q", joined, want)
		}
	}
	if strings.Contains(joined, "approval_policy=") {
		t.Fatalf("Amux MCP settings changed the provider approval policy: %q", joined)
	}
}

func TestCodexMCPPolicySettingsRequireConfiguredAmuxServer(t *testing.T) {
	command := []string{"codex", "app-server"}
	if got := appendMCPConfig(command, nil); !reflect.DeepEqual(got, command) {
		t.Fatalf("Codex settings were added without MCP: %#v", got)
	}
}

func TestMCPConfigPreservesExplicitPolicyOverrides(t *testing.T) {
	config := &process.MCPConfig{Command: "/opt/amux", Args: []string{"mcp"}}
	forms := []struct {
		name string
		args func(string, string) []string
	}{
		{name: "split short", args: func(key, value string) []string { return []string{"-c", key + "=" + value} }},
		{name: "attached short", args: func(key, value string) []string { return []string{"-c" + key + "=" + value} }},
		{name: "split long", args: func(key, value string) []string { return []string{"--config", key + "=" + value} }},
		{name: "attached long", args: func(key, value string) []string { return []string{"--config=" + key + "=" + value} }},
	}
	policies := []struct {
		key, value string
	}{
		{key: "mcp_servers.amux.default_tools_approval_mode", value: `"deny"`},
		{key: "tools.update_plan.enabled", value: "true"},
		{key: "sandbox_mode", value: `"workspace-write"`},
	}
	for _, policy := range policies {
		for _, form := range forms {
			t.Run(policy.key+"/"+form.name, func(t *testing.T) {
				command := append([]string{"codex", "app-server"}, form.args(policy.key, policy.value)...)
				got := appendMCPConfig(command, config)
				joined := strings.Join(got, " ")
				if count := strings.Count(joined, policy.key+"="); count != 1 {
					t.Fatalf("explicit policy occurs %d times in %q, want exactly once", count, joined)
				}
				if !strings.Contains(joined, policy.key+"="+policy.value) {
					t.Fatalf("explicit policy override was not retained: %q", joined)
				}
				other := "tools.update_plan.enabled=false"
				if policy.key == "tools.update_plan.enabled" {
					other = `mcp_servers.amux.default_tools_approval_mode="approve"`
				}
				if !strings.Contains(joined, other) {
					t.Fatalf("unoverridden native default %q is missing: %q", other, joined)
				}
				if strings.Contains(joined, "approval_policy=") {
					t.Fatalf("MCP config changed the provider approval policy: %q", joined)
				}
			})
		}
	}
}

func TestMCPConfigEscapesControlCharactersAsTOMLStrings(t *testing.T) {
	got := appendMCPConfig([]string{"codex", "app-server"}, &process.MCPConfig{
		Command: "/tmp/amux\x01binary", Args: []string{"mcp", "--project", "line\nbreak"},
	})
	joined := strings.Join(got, " ")
	if strings.Contains(joined, `\x01`) || !strings.Contains(joined, `\u0001`) || !strings.Contains(joined, `line\nbreak`) {
		t.Fatalf("unsafe TOML escaping: %q", joined)
	}
}

func TestDeveloperInstructionsPreserveExplicitCommandLineOverride(t *testing.T) {
	for _, command := range [][]string{
		{"codex", "app-server", "-c", "developer_instructions='user value'"},
		{"codex", "app-server", "-cdeveloper_instructions='user value'"},
		{"codex", "app-server", "--config", "developer_instructions='user value'"},
		{"codex", "app-server", "--config=developer_instructions='user value'"},
	} {
		got := appendDeveloperInstructions(command, "amux value")
		if !reflect.DeepEqual(got, command) {
			t.Fatalf("user config override changed: got=%q want=%q", got, command)
		}
	}
	got := appendDeveloperInstructions([]string{"codex", "app-server"}, "amux value")
	if len(got) != 4 || got[2] != "--config" || !strings.HasPrefix(got[3], "developer_instructions=") {
		t.Fatalf("missing Amux developer instruction config: %q", got)
	}
}
