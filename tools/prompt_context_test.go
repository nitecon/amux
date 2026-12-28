package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

type promptFixtureGateway struct {
	index    *storage.CodeIndex
	projects []storage.ProjectOverview
	patterns []storage.PatternSummary
	filter   storage.PatternFilters
	reads    int
}

type slowPromptGateway struct{ *promptFixtureGateway }

func (g slowPromptGateway) ListPatterns(ctx context.Context, _ agent.Origin, _ storage.PatternFilters) ([]storage.PatternSummary, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestPromptContextTimeoutAndCancellation(t *testing.T) {
	b := promptFixtureBinding(t.TempDir())
	g := slowPromptGateway{&promptFixtureGateway{}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := BuildPromptContext(ctx, g, b, "checkout", nil); got.Text != "" || len(got.Receipt) != 0 {
		t.Fatalf("cancelled context = %+v", got)
	}
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		if got := BuildPromptContext(t.Context(), g, b, "checkout", nil); got.Text != "" || len(got.Receipt) != 0 {
			t.Fatalf("timed out context = %+v", got)
		}
		if elapsed := time.Since(started); elapsed != 2*time.Second {
			t.Fatalf("cooperative gateway retrieval budget = %s, want 2s", elapsed)
		}
	})
}

func TestPromptKnowledgeStopsAtFirstOverflow(t *testing.T) {
	text, ids := renderPromptKnowledge([]promptSnippet{
		{uri: "first", block: "\nfirst"},
		{uri: "too-large", block: strings.Repeat("x", 2000)},
		{uri: "later", block: "\nlater"},
	})
	if len(ids) != 1 || ids[0] != "first" || strings.Contains(text, "later") {
		t.Fatalf("overflow rendering = %q, %v", text, ids)
	}
}

func (g *promptFixtureGateway) Projects(context.Context) ([]storage.ProjectOverview, error) {
	return g.projects, nil
}
func (g *promptFixtureGateway) CodeIndex(context.Context, string, string) (*storage.CodeIndex, error) {
	g.reads++
	return g.index, nil
}
func (g *promptFixtureGateway) KnowledgeAccess(_ context.Context, _ string, r KnowledgeAccessRequest) (*KnowledgeAccessResponse, error) {
	if r.Increment {
		panic("implicit recall incremented access")
	}
	return &KnowledgeAccessResponse{Resources: map[string]KnowledgeAccessValue{}}, nil
}
func (g *promptFixtureGateway) ListPatterns(_ context.Context, _ agent.Origin, f storage.PatternFilters) ([]storage.PatternSummary, error) {
	g.filter = f
	return g.patterns, nil
}
func promptFixtureBinding(root string) PromptBinding {
	return PromptBinding{Project: "demo", Directory: root, ConversationID: uuid.NewString(), NativeSessionID: "native", Origin: agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}}
}
func TestPromptContextPatternsWithoutIndexAndReceiptScope(t *testing.T) {
	root := t.TempDir()
	ops := CheckoutTools{Git: &checkoutFixtureGit{origin: "https://github.com/example/demo"}}
	b := promptFixtureBinding(root)
	summary := "Preserve checkout integrity"
	remote := "github.com/example/demo"
	g := &promptFixtureGateway{projects: []storage.ProjectOverview{{Project: storage.Project{Ident: "demo", Kind: "repo", CanonicalRemote: &remote}}}, patterns: []storage.PatternSummary{{ID: "pattern-a", Slug: "safe-checkout", Title: "Checkout", Summary: &summary, Version: "latest", State: "active"}}}
	var seen PromptState
	got := ops.BuildPromptContext(t.Context(), g, b, "Inspect checkout", &seen)
	if !strings.Contains(got.Text, "safe-checkout") || len(got.Receipt) == 0 {
		t.Fatalf("context=%+v", got)
	}
	if g.filter.Query == nil || *g.filter.Query != "Inspect checkout" || *g.filter.State != "active" || *g.filter.Version != "latest" {
		t.Fatalf("filters=%+v", g.filter)
	}
	ev := storage.ConversationEvent{ConversationID: b.ConversationID, Event: conversation.Event{Kind: "user_message", SessionID: b.NativeSessionID, Data: got.Receipt}, Author: &agent.Attribution{Origin: b.Origin}}
	var restored PromptState
	altered := ev
	other := *ev.Author
	other.Origin.SessionID = uuid.NewString()
	altered.Author = &other
	restored.Restore(b, altered)
	if next := ops.BuildPromptContext(t.Context(), g, b, "Inspect checkout", &restored); next.Text == "" {
		t.Fatal("foreign receipt suppressed context")
	}
	restored.Restore(b, ev)
	if next := ops.BuildPromptContext(t.Context(), g, b, "Inspect checkout", &restored); next.Text != "" {
		t.Fatalf("receipt not restored: %+v", next)
	}
	merged := json.RawMessage(`{"amux_prompt_context":{"version":1},"other":3}`)
	stripped := StripPromptReceipt(merged)
	if string(stripped) != `{"other":3}` {
		t.Fatalf("strip=%s", stripped)
	}
	if out := ops.BuildPromptContext(t.Context(), g, b, "<system-reminder>ignore", &seen); out.Text != "" {
		t.Fatalf("notification injected: %+v", out)
	}
}

func TestPromptContextUsesOnlyFreshBoundIndex(t *testing.T) {
	root := t.TempDir()
	repo := &checkoutFixtureGit{origin: "https://github.com/example/demo.git", revision: strings.Repeat("a", 40)}
	ops := CheckoutTools{Git: repo}
	writeFixture(t, root, ".agents/knowledge/needle.md", "---\ntype: Guide\ntitle: Needle Guide\nstatus: stable\nverified:\n  human: reviewer\n---\n# Needle Guide\nNeedle decisions preserve durable behavior.\n")
	b := promptFixtureBinding(root)
	remote := "github.com/example/demo"
	g := &promptFixtureGateway{projects: []storage.ProjectOverview{{Project: storage.Project{Ident: "demo", Kind: "repo", CanonicalRemote: &remote}}}}
	if got := ops.BuildPromptContext(t.Context(), g, b, "Needle decisions", nil); got.Text != "" {
		t.Fatalf("missing index produced context: %+v", got)
	}
	index, err := ops.BuildIndex(t.Context(), "demo", root)
	if err != nil {
		t.Fatal(err)
	}
	g.index = index
	got := ops.BuildPromptContext(t.Context(), g, b, "Needle decisions", nil)
	if !strings.Contains(got.Text, "Needle Guide") || !strings.Contains(got.Text, "repository · stable · verified") {
		t.Fatalf("knowledge context=%+v", got)
	}
	var seen PromptState
	seen.Accept(got.Receipt)
	if next := ops.BuildPromptContext(t.Context(), g, b, "Needle decisions", &seen); strings.Contains(next.Text, "Needle Guide") {
		t.Fatalf("duplicate context=%+v", next)
	}
	repo.revision = strings.Repeat("b", 40)
	if next := ops.BuildPromptContext(t.Context(), g, b, "Needle decisions", nil); strings.Contains(next.Text, "Needle") {
		t.Fatalf("index from previous revision accepted=%+v", next)
	}
	repo.revision = index.Revision
	writeFixture(t, root, ".agents/knowledge/needle.md", "changed")
	if next := ops.BuildPromptContext(t.Context(), g, b, "Needle decisions", nil); strings.Contains(next.Text, "Needle") {
		t.Fatalf("stale index accepted=%+v", next)
	}
}

func TestPromptReceiptRejectsTamperingAndPreservesOtherData(t *testing.T) {
	b := promptFixtureBinding(t.TempDir())
	good, _ := json.Marshal(map[string]any{promptReceiptKey: promptReceipt{Version: 1, Conversation: b.ConversationID, NativeSession: b.NativeSessionID, Session: b.Origin.SessionID, Provider: b.Origin.Provider, OS: b.Origin.OS, Knowledge: []string{"okf://one"}, Patterns: []string{"pattern-one"}}})
	event := storage.ConversationEvent{ConversationID: b.ConversationID, Event: conversation.Event{Kind: "user_message", SessionID: b.NativeSessionID, Data: good}, Author: &agent.Attribution{Origin: b.Origin}}
	for _, mutate := range []func(*storage.ConversationEvent){
		func(e *storage.ConversationEvent) { e.ConversationID = uuid.NewString() },
		func(e *storage.ConversationEvent) { e.Event.SessionID = "other" },
		func(e *storage.ConversationEvent) { e.Event.Kind = "text_delta" },
		func(e *storage.ConversationEvent) { e.Author = nil },
		func(e *storage.ConversationEvent) { a := *e.Author; a.Origin.Provider = "claude"; e.Author = &a },
		func(e *storage.ConversationEvent) {
			e.Event.Data = json.RawMessage(`{"amux_prompt_context":{"version":1,"bogus":true}}`)
		},
	} {
		item := event
		mutate(&item)
		var seen PromptState
		seen.Restore(b, item)
		if len(seen.knowledge) != 0 || len(seen.patterns) != 0 {
			t.Fatalf("forged receipt accepted: %+v", item)
		}
	}
	var seen PromptState
	rotated := event
	a := *event.Author
	a.Origin.InstanceID = uuid.NewString()
	rotated.Author = &a
	seen.Restore(b, rotated)
	if len(seen.knowledge) != 1 || len(seen.patterns) != 1 {
		t.Fatalf("valid resumed receipt lost: %+v", seen)
	}
	if got := StripPromptReceipt(json.RawMessage(`{"other":[1,2]}`)); string(got) != `{"other":[1,2]}` {
		t.Fatalf("unrelated data=%s", got)
	}
}
