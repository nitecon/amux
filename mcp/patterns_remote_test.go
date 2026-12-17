package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestRemotePatternMCPRealGateway(t *testing.T) {
	ctx := t.Context()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	t.Setenv("AMUX_PATTERN_FIXTURE_KEY", "fixture-key")
	store, err := openMCPFixture(ctx, filepath.Join(t.TempDir(), "patterns.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.InsertProject(ctx, storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	})
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	unauthorized, err := http.Get(host.URL + "/v1/patterns")
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status %d", unauthorized.StatusCode)
	}
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_PATTERN_FIXTURE_KEY"}); err != nil {
		t.Fatal(err)
	}
	actor := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	dir := t.TempDir()
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	sv, cl := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- Start(runCtx, sv, Binding{Native: true, Project: "alpha", ConversationID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Origin: actor, Directory: &dir})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	sdkClient := sdk.NewClient(&sdk.Implementation{Name: "pattern-fixture", Version: "1"}, nil)
	session, err := sdkClient.Connect(runCtx, cl, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	call := func(name string, args any, out any) {
		t.Helper()
		r, e := session.CallTool(runCtx, &sdk.CallToolParams{Name: name, Arguments: args})
		if e != nil || r.IsError || len(r.Content) != 1 {
			t.Fatalf("%s: %+v %v", name, r, e)
		}
		text, ok := r.Content[0].(*sdk.TextContent)
		if !ok {
			t.Fatalf("content %T", r.Content[0])
		}
		if e = json.Unmarshal([]byte(text.Text), out); e != nil {
			t.Fatalf("%s decode %v: %s", name, e, text.Text)
		}
	}
	category := `lang/"go"_%\path`
	var p tools.RemotePattern
	call("pattern_create", map[string]any{"title": "Fixture pattern", "slug": "fixture-pattern", "body": "description", "version": "latest", "labels": []string{"go", "category:discard"}, "categories": []string{category, category}}, &p)
	if p.Author != actor.SessionID || !reflect.DeepEqual(p.Labels, []string{"go"}) || !reflect.DeepEqual(p.Categories, []string{category}) {
		t.Fatalf("create %+v", p)
	}
	id := p.ID
	raw, err := store.GetPattern(ctx, id)
	if err != nil || !reflect.DeepEqual(raw.Labels, []string{"go", "category:" + category}) {
		t.Fatalf("stored %+v %v", raw, err)
	}
	var listed []tools.RemotePatternSummary
	call("pattern_list", map[string]any{"category": category}, &listed)
	if len(listed) != 1 || listed[0].ID != id {
		t.Fatalf("escaped category list %+v", listed)
	}
	call("pattern_search", map[string]any{"query": "Fixture", "label": "go", "category": category}, &listed)
	if len(listed) != 1 || listed[0].ID != id {
		t.Fatalf("combined search %+v", listed)
	}
	call("pattern_list", map[string]any{"category": "lang/no-match"}, &listed)
	if len(listed) != 0 {
		t.Fatalf("false category match %+v", listed)
	}
	var draft tools.RemotePattern
	call("pattern_create", map[string]any{"title": "Draft only", "body": "draft content"}, &draft)
	if draft.Version != "draft" || draft.State != "active" {
		t.Fatalf("create defaults %+v", draft)
	}
	call("pattern_list", map[string]any{}, &listed)
	if len(listed) != 1 || listed[0].ID != id {
		t.Fatalf("list defaults %+v", listed)
	}
	call("pattern_search", map[string]any{"query": "Draft"}, &listed)
	if len(listed) != 1 || listed[0].ID != draft.ID {
		t.Fatalf("search defaults %+v", listed)
	}
	var retired tools.RemotePattern
	call("pattern_create", map[string]any{"title": "Retired pattern", "body": "old", "version": "superseded", "superseded_by": draft.ID}, &retired)
	if retired.Version != "superseded" || retired.SupersededBy == nil || *retired.SupersededBy != draft.ID {
		t.Fatalf("superseded create %+v", retired)
	}
	call("pattern_update", map[string]any{"id": id, "version": "superseded", "superseded_by": draft.ID}, &p)
	if p.Version != "superseded" || p.SupersededBy == nil || *p.SupersededBy != draft.ID {
		t.Fatalf("superseded update %+v", p)
	}
	call("pattern_update", map[string]any{"id": id, "version": "latest", "superseded_by": ""}, &p)
	if p.Version != "latest" || p.SupersededBy != nil {
		t.Fatalf("clear supersession %+v", p)
	}
	call("pattern_get", map[string]any{"id": "fixture-pattern"}, &p)
	if p.ID != id {
		t.Fatalf("slug get %+v", p)
	}
	var checks []tools.PatternCheck
	call("pattern_check", map[string]any{}, &checks)
	if len(checks) != 0 {
		t.Fatalf("missing local patterns: %+v", checks)
	}
	var usage tools.PatternUsage
	call("pattern_use", map[string]any{"id": "fixture-pattern", "paths": []string{`src\file.go`, `src/file.go`}}, &usage)
	if usage.ID != id || !reflect.DeepEqual(usage.Paths, []string{"src/file.go"}) {
		t.Fatalf("recorded: %+v", usage)
	}
	body, err := os.ReadFile(filepath.Join(dir, ".patterns"))
	if err != nil || string(body) != id+":\n  - src/file.go\n" {
		t.Fatalf("patterns file %q %v", body, err)
	}
	call("pattern_check", map[string]any{}, &checks)
	if len(checks) != 1 || checks[0].Pattern.ID != id || checks[0].Status != "active" {
		t.Fatalf("checks: %+v", checks)
	}
	call("pattern_use", map[string]any{"id": retired.ID}, &usage)
	call("pattern_check", map[string]any{}, &checks)
	if len(checks) != 2 || checks[1].Status != "superseded" || checks[1].Replacement == nil || *checks[1].Replacement != draft.ID {
		t.Fatalf("superseded check: %+v", checks)
	}
	catalog := `{"patterns":[{"title":"Authored","slug":"authored-pattern","body":"first","author":"human author","categories":["team/guides"]},{"title":"Bound","slug":"bound-pattern","body":"second"}]}`
	if err = os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(catalog), 0600); err != nil {
		t.Fatal(err)
	}
	var published tools.PatternPublishResult
	call("pattern_publish", map[string]any{"file": "catalog.json"}, &published)
	if published.Created != 2 || len(published.Items) != 2 || published.Items[0].Pattern.Author != "human author" || published.Items[1].Pattern.Author != actor.SessionID || !reflect.DeepEqual(published.Items[0].Pattern.Categories, []string{"team/guides"}) {
		t.Fatalf("publish: %+v", published)
	}
	call("pattern_publish", map[string]any{"file": "catalog.json"}, &published)
	if published.Updated != 2 || published.Created != 0 {
		t.Fatalf("republish: %+v", published)
	}
	call("pattern_update", map[string]any{"id": id, "labels": []string{"new"}}, &p)
	if !reflect.DeepEqual(p.Labels, []string{"new"}) || len(p.Categories) != 0 {
		t.Fatalf("label replacement %+v", p)
	}
	call("pattern_update", map[string]any{"id": id, "categories": []string{category}}, &p)
	if len(p.Labels) != 0 || !reflect.DeepEqual(p.Categories, []string{category}) {
		t.Fatalf("category replacement %+v", p)
	}
	call("pattern_update", map[string]any{"id": id, "labels": []string{}, "categories": []string{}}, &p)
	if !reflect.DeepEqual(p.Categories, []string{category}) {
		t.Fatalf("empty update %+v", p)
	}
	var comment storage.PatternComment
	call("pattern_comment", map[string]any{"id": "fixture-pattern", "content": "review note"}, &comment)
	if comment.Author != actor.SessionID || comment.AuthorType != "agent" || comment.PatternID != id {
		t.Fatalf("comment %+v", comment)
	}
	var comments []storage.PatternComment
	call("pattern_comments", map[string]any{"id": id}, &comments)
	if len(comments) != 1 || comments[0].ID != comment.ID {
		t.Fatalf("comments %+v", comments)
	}
	bad, e := session.CallTool(runCtx, &sdk.CallToolParams{Name: "pattern_comment", Arguments: map[string]any{"id": id, "content": "spoof", "author_type": "user"}})
	if e == nil && !bad.IsError {
		t.Fatal("author override accepted")
	}
	var deleted struct {
		Deleted bool `json:"deleted"`
	}
	call("pattern_delete", map[string]any{"id": "fixture-pattern"}, &deleted)
	if !deleted.Deleted {
		t.Fatal("not deleted")
	}
	if item, err := store.GetPattern(ctx, id); err != nil || item != nil {
		t.Fatalf("still exists %+v %v", item, err)
	}
}

func TestPatternPublishLookupErrorsDoNotWrite(t *testing.T) {
	for _, status := range []int{404, 401, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var writes atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.WriteHeader(status)
					return
				}
				writes.Add(1)
				_, _ = fmt.Fprint(w, `{"id":"one","slug":"new","author":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}`)
			}))
			defer host.Close()
			c, err := gatewayclient.New(host.URL, "key", nil)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err = os.WriteFile(filepath.Join(dir, "one.json"), []byte(`{"title":"New","slug":"new","body":"text"}`), 0600); err != nil {
				t.Fatal(err)
			}
			actor := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
			result, err := tools.PublishPatterns(context.Background(), boundPatternGateway{c, worker.HandoffBinding{Owner: actor}}, dir, "one.json", tools.PatternOverrides{})
			if status == 404 {
				if err != nil || writes.Load() != 1 || result.Created != 1 {
					t.Fatalf("404 result=%+v writes=%d err=%v", result, writes.Load(), err)
				}
			} else if err == nil || writes.Load() != 0 {
				t.Fatalf("%d result=%+v writes=%d err=%v", status, result, writes.Load(), err)
			}
		})
	}
}
