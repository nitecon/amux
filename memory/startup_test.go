package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/nitecon/amux/storage"
)

type recallTransport func(context.Context, string, RetrievalRequest) (*RetrievalResponse, error)

func (f recallTransport) RetrieveMemories(ctx context.Context, project string, req RetrievalRequest) (*RetrievalResponse, error) {
	return f(ctx, project, req)
}

func TestStartupRecallNativeScopeAndLimit(t *testing.T) {
	transport := recallTransport(func(ctx context.Context, project string, req RetrievalRequest) (*RetrievalResponse, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 5*time.Second || project != "stable-project" || req.Query != "stable-project project decisions and conventions" || req.Limit != 5 {
			t.Fatalf("request %q %+v deadline %v", project, req, deadline)
		}
		return &RetrievalResponse{Results: []RetrievalResult{
			{Memory: storage.GatewayMemory{ProjectIdent: "stable-project", Content: "local"}},
			{Memory: storage.GatewayMemory{ProjectIdent: GlobalScopeIdent, Content: "global"}},
			{Memory: storage.GatewayMemory{ProjectIdent: "another-project", Content: "prior"}},
		}}, nil
	})
	got := StartupRecall(t.Context(), transport, "stable-project")
	for _, part := range []string{"[bound project: stable-project] local", "[global: __global__] global", "[prior art: another-project] prior"} {
		if !strings.Contains(got, part) {
			t.Fatalf("missing %q: %s", part, got)
		}
	}
	if got := StartupRecall(t.Context(), transport, ""); got != "" {
		t.Fatalf("empty scope: %q", got)
	}
}

func TestStartupRecallBoundUTF8AndFailSoft(t *testing.T) {
	big := recallTransport(func(context.Context, string, RetrievalRequest) (*RetrievalResponse, error) {
		return &RetrievalResponse{Results: []RetrievalResult{{Memory: storage.GatewayMemory{ProjectIdent: "p", Content: strings.Repeat("界", 8000) + string([]byte{0xff})}}}}, nil
	})
	failed := recallTransport(func(context.Context, string, RetrievalRequest) (*RetrievalResponse, error) {
		return nil, errors.New("offline")
	})
	tests := []struct {
		name       string
		transport  recallTransport
		canceled   bool
		wantRecall bool
	}{
		{name: "bounded UTF-8", transport: big, wantRecall: true},
		{name: "retrieval failure", transport: failed},
		{name: "already canceled", transport: big, canceled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			if tt.canceled {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			got := StartupRecall(ctx, tt.transport, "p")
			if (got != "") != tt.wantRecall || len(got) > 10000 || !utf8.ValidString(got) {
				t.Errorf("StartupRecall()\n Recv: nonempty=%v bytes=%d valid UTF-8=%v\n Want: nonempty=%v at most 10000 bytes valid UTF-8", got != "", len(got), utf8.ValidString(got), tt.wantRecall)
			}
		})
	}
	t.Run("in-flight cancellation", func(t *testing.T) {
		started := make(chan struct{})
		blocking := recallTransport(func(ctx context.Context, _ string, _ RetrievalRequest) (*RetrievalResponse, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan string, 1)
		go func() { done <- StartupRecall(ctx, blocking, "p") }()
		<-started
		cancel()
		if got := <-done; got != "" {
			t.Errorf("StartupRecall() after cancellation\n Recv: %q\n Want: empty string", got)
		}
	})
}

func TestTurnRecallUsesOriginalPromptAndBounds(t *testing.T) {
	tests := []struct {
		name, prompt string
		canceled     bool
		wantCalls    int
	}{
		{name: "original prompt and bounded UTF-8", prompt: "  original prompt\n", wantCalls: 1},
		{name: "blank prompt", prompt: " \n"},
		{name: "already canceled", prompt: "query", canceled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			transport := recallTransport(func(ctx context.Context, project string, req RetrievalRequest) (*RetrievalResponse, error) {
				calls++
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 5*time.Second || project != "project" || req.Query != tt.prompt || req.Limit != 5 {
					t.Errorf("retrieval request\n Recv: project=%q query=%q limit=%d deadline=%v\n Want: project=%q query=%q limit=5 deadline within five seconds", project, req.Query, req.Limit, deadline, "project", tt.prompt)
				}
				return &RetrievalResponse{Results: []RetrievalResult{{Memory: storage.GatewayMemory{ProjectIdent: project, Content: strings.Repeat("界", 8000)}}}}, nil
			})
			ctx := t.Context()
			if tt.canceled {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			got, err := TurnRecall(ctx, transport, "project", tt.prompt)
			wantRecall := tt.wantCalls > 0
			if err != nil || calls != tt.wantCalls || (got != "") != wantRecall || len(got) > 10000 || !utf8.ValidString(got) {
				t.Errorf("TurnRecall(%q)\n Recv: calls=%d nonempty=%v bytes=%d valid UTF-8=%v error=%v\n Want: calls=%d nonempty=%v at most 10000 bytes valid UTF-8 and nil error", tt.prompt, calls, got != "", len(got), utf8.ValidString(got), err, tt.wantCalls, wantRecall)
			}
		})
	}
}

func TestTurnRecallBoundsQueryWithoutSplittingUTF8(t *testing.T) {
	prompt := strings.Repeat("x", searchMaxQueryBytes-1) + "界 remaining task text"
	calls := 0
	transport := recallTransport(func(_ context.Context, _ string, request RetrievalRequest) (*RetrievalResponse, error) {
		calls++
		if err := ValidateRetrievalRequest(request); err != nil || !strings.HasPrefix(prompt, request.Query) || len(request.Query) != searchMaxQueryBytes-1 {
			t.Fatalf("bounded query: bytes=%d valid=%v err=%v", len(request.Query), utf8.ValidString(request.Query), err)
		}
		return &RetrievalResponse{}, nil
	})
	TurnRecall(t.Context(), transport, "project", prompt)
	if calls != 1 {
		t.Fatalf("recall calls=%d", calls)
	}
}

func TestTurnRecallCancellationAndResultLimit(t *testing.T) {
	started := make(chan struct{})
	blocking := recallTransport(func(ctx context.Context, _ string, _ RetrievalRequest) (*RetrievalResponse, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan string, 1)
	go func() {
		got, err := TurnRecall(ctx, blocking, "project", "prompt")
		if err != nil {
			got = "canceled turn reported: " + err.Error()
		}
		done <- got
	}()
	<-started
	cancel()
	if got := <-done; got != "" {
		t.Fatalf("canceled recall: %q", got)
	}
	many := recallTransport(func(context.Context, string, RetrievalRequest) (*RetrievalResponse, error) {
		results := make([]RetrievalResult, 6)
		for i := range results {
			results[i].Memory = storage.GatewayMemory{ProjectIdent: "project", Content: fmt.Sprintf("result-%d", i)}
		}
		return &RetrievalResponse{Results: results}, nil
	})
	got, _ := TurnRecall(t.Context(), many, "project", "prompt")
	if !strings.Contains(got, "result-4") || strings.Contains(got, "result-5") {
		t.Fatalf("result limit: %q", got)
	}
}

func TestFormatRecallPreservesOrderAndBoundsUTF8(t *testing.T) {
	results := []RetrievalResult{
		{Memory: storage.GatewayMemory{ProjectIdent: "demo", Content: "local"}},
		{Memory: storage.GatewayMemory{ProjectIdent: GlobalScopeIdent, Content: "global"}},
		{Memory: storage.GatewayMemory{ProjectIdent: "other", Content: "prior"}},
		{Memory: storage.GatewayMemory{ProjectIdent: "demo", Content: "deleted", Tombstone: true}},
		{Memory: storage.GatewayMemory{ProjectIdent: "demo", Content: strings.Repeat("界", 8000) + string([]byte{0xff})}},
	}
	out := FormatRecall("demo", results)
	if !strings.HasPrefix(out, "[bound project: demo] local\n[global: __global__] global\n[prior art: other] prior\n") || strings.Contains(out, "deleted") || len(out) > 10000 || !utf8.ValidString(out) {
		t.Fatalf("format size=%d valid=%v prefix=%q", len(out), utf8.ValidString(out), out[:min(len(out), 100)])
	}
	many := make([]RetrievalResult, 7)
	for i := range many {
		many[i].Memory = storage.GatewayMemory{ProjectIdent: "demo", Content: fmt.Sprintf("item-%d", i)}
	}
	if got := FormatRecall("demo", many); !strings.Contains(got, "item-6") {
		t.Fatalf("explicit formatter incorrectly capped at five: %q", got)
	}
	invalid := FormatRecall("demo", []RetrievalResult{{Memory: storage.GatewayMemory{ProjectIdent: "demo", Content: string([]byte{0xff}) + "valid"}}})
	if !utf8.ValidString(invalid) || !strings.Contains(invalid, "�valid") {
		t.Fatalf("invalid UTF-8 was not repaired: %q", invalid)
	}
}

func TestFormatRecallIncludesNativeGraphDistance(t *testing.T) {
	relation := "supports"
	distance := 2
	got := FormatRecall("demo", []RetrievalResult{{
		Memory:        storage.GatewayMemory{ProjectIdent: "demo", Content: "related current record"},
		GraphRelation: &relation,
		GraphDistance: &distance,
	}})
	if got != "[bound project: demo] [neighbor=supports@2] related current record\n" {
		t.Fatalf("graph recall=%q", got)
	}
}

func TestTurnRecallReportsFailureAndExceededBudget(t *testing.T) {
	failed := recallTransport(func(context.Context, string, RetrievalRequest) (*RetrievalResponse, error) {
		return nil, errors.New("offline")
	})
	if got, err := TurnRecall(t.Context(), failed, "project", "prompt"); got != "" || err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("failed recall = %q, %v", got, err)
	}
	empty := recallTransport(func(context.Context, string, RetrievalRequest) (*RetrievalResponse, error) { return nil, nil })
	if got, err := TurnRecall(t.Context(), empty, "project", "prompt"); got != "" || err == nil {
		t.Fatalf("missing response = %q, %v", got, err)
	}
	none := recallTransport(func(context.Context, string, RetrievalRequest) (*RetrievalResponse, error) {
		return &RetrievalResponse{}, nil
	})
	if got, err := TurnRecall(t.Context(), none, "project", "prompt"); got != "" || err != nil {
		t.Fatalf("no matching memories must not be a failure: %q, %v", got, err)
	}
	synctest.Test(t, func(t *testing.T) {
		slow := recallTransport(func(ctx context.Context, _ string, _ RetrievalRequest) (*RetrievalResponse, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		start := time.Now()
		got, err := TurnRecall(t.Context(), slow, "project", "prompt")
		if got != "" || err == nil || !strings.Contains(err.Error(), "budget") || time.Since(start) != recallBudget {
			t.Fatalf("slow recall = %q, %v after %s", got, err, time.Since(start))
		}
	})
}
