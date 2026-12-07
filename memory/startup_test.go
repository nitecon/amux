package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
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
	got := StartupRecall(t.Context(), big, "p")
	if len(got) > 10000 || !utf8.ValidString(got) || got == "" {
		t.Fatalf("invalid bound: %d %v", len(got), utf8.ValidString(got))
	}
	failed := recallTransport(func(context.Context, string, RetrievalRequest) (*RetrievalResponse, error) {
		return nil, errors.New("offline")
	})
	if got := StartupRecall(t.Context(), failed, "p"); got != "" {
		t.Fatalf("error leaked: %q", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := StartupRecall(ctx, big, "p"); got != "" {
		t.Fatalf("canceled recall: %q", got)
	}
	started := make(chan struct{})
	blocking := recallTransport(func(ctx context.Context, _ string, _ RetrievalRequest) (*RetrievalResponse, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel = context.WithCancel(t.Context())
	done := make(chan string, 1)
	go func() { done <- StartupRecall(ctx, blocking, "p") }()
	<-started
	cancel()
	if got := <-done; got != "" {
		t.Fatalf("in-flight canceled recall: %q", got)
	}
}
