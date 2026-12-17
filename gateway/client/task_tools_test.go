package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	server "github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestReviewTaskToolsPreferAvailablePeerAndPermitFallback(t *testing.T) {
	ctx := context.Background()
	s, err := openGatewayClientFixture(ctx, filepath.Join(t.TempDir(), "reviews.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.InsertProject(ctx, storage.Project{Ident: "reviews", ChannelName: "reviews", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	peer := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "linux"}
	source, err := s.InsertTask(ctx, storage.TaskInsert{Project: "reviews", Title: "Source work", Reporter: "user", RootReason: stringValue("user-directed"), Details: stringValue("Review claim integration")}, &owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTaskWorkflow(ctx, "reviews", source.ID, storage.TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage(`["main.go"]`)}, &owner); err != nil {
		t.Fatal(err)
	}
	reviews, err := s.TaskReviewChildren(ctx, "reviews", source.ID)
	if err != nil || len(reviews) != 2 {
		t.Fatalf("reviews %+v %v", reviews, err)
	}
	review := reviews[0]
	c, err := s.CreateConversation(ctx, "reviews", review.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	activity := now.Add(-time.Minute).UnixMilli()
	report := storage.PresenceReport{Source: "peers", Sequence: 1, Agents: []storage.PresenceAgent{
		{ProjectIdent: "reviews", Origin: owner, ReviewContextClear: true, AutoAssign: true, LastActivityAt: &activity},
		{ProjectIdent: "reviews", Origin: peer, AutoAssign: true, LastActivityAt: &activity},
	}}
	if _, err := s.ReportPresence(ctx, report, now); err != nil {
		t.Fatal(err)
	}
	opened, err := s.CreateConversation(ctx, "reviews", review.ID, &owner)
	if err != nil || opened.ID != review.ID || opened.Owner.SessionID != "" {
		t.Fatalf("opening a review bypassed the explicit claim: %+v %v", opened, err)
	}
	h, err := server.NewHandler(s, "key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(h)
	defer host.Close()
	client, err := New(host.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"id": review.ID})
	result, err := client.CallTaskTool(ctx, "reviews", c.ID, owner, "task_claim", args)
	if err != nil || !result.IsError {
		t.Fatalf("worse reviewer bypassed ready peer: %+v %v", result, err)
	}
	report.Sequence++
	report.Agents[1].Busy = true
	if _, err := s.ReportPresence(ctx, report, now); err != nil {
		t.Fatal(err)
	}
	result, err = client.CallTaskTool(ctx, "reviews", c.ID, owner, "task_claim", args)
	if err != nil || !result.IsError {
		t.Fatalf("claim with busy peer: %+v %v", result, err)
	}
	report.Sequence++
	report.Agents = report.Agents[:1]
	if _, err := s.ReportPresence(ctx, report, now); err != nil {
		t.Fatal(err)
	}
	result, err = client.CallTaskTool(ctx, "reviews", c.ID, owner, "task_claim", args)
	if err != nil || result.IsError {
		t.Fatalf("sole reviewer: %+v %v", result, err)
	}
	sourceBefore, err := s.Task(ctx, "reviews", source.ID)
	if err != nil {
		t.Fatal(err)
	}
	releaseArgs, _ := json.Marshal(map[string]any{"id": review.ID, "reason": "I authored this change"})
	result, err = client.CallTaskTool(ctx, "reviews", c.ID, owner, "task_release", releaseArgs)
	if err != nil || result.IsError {
		t.Fatalf("decline: %+v %v", result, err)
	}
	released, err := s.Task(ctx, "reviews", review.ID)
	if err != nil || released.Task.Status != "todo" || released.Task.OwnerOrigin != nil || len(released.Comments) == 0 || released.Comments[len(released.Comments)-1].Content != "I authored this change" {
		t.Fatalf("release state: %+v %v", released, err)
	}
	sourceAfter, err := s.Task(ctx, "reviews", source.ID)
	if err != nil || !reflect.DeepEqual(sourceBefore, sourceAfter) {
		t.Fatalf("decline changed source: %+v %v", sourceAfter, err)
	}
	result, err = client.CallTaskTool(ctx, "reviews", c.ID, owner, "task_claim", args)
	if err != nil || !result.IsError {
		t.Fatalf("declining reviewer reclaimed review: %+v %v", result, err)
	}
	result, err = client.CallTaskTool(ctx, "reviews", c.ID, peer, "task_claim", args)
	if err != nil || result.IsError {
		t.Fatalf("replacement reviewer: %+v %v", result, err)
	}
	args, _ = json.Marshal(map[string]any{"id": review.ID, "changeset": nil})
	result, err = client.CallTaskTool(ctx, "reviews", c.ID, peer, "task_done", args)
	if err != nil || result.IsError {
		t.Fatalf("review completion failed: %+v %v", result, err)
	}
	children, err := s.TaskReviewChildren(ctx, "reviews", review.ID)
	if err != nil || len(children) != 0 {
		t.Fatalf("review spawned another review chain: %+v %v", children, err)
	}
}

func stringValue(value string) *string { return &value }

func TestExtractSingleTextJSON(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content []storage.ToolText
		want    string
		wantErr bool
	}{
		{name: "one JSON text", content: []storage.ToolText{{Type: "text", Text: `{"ok":true}`}}, want: `{"ok":true}`},
		{name: "one JSON null", content: []storage.ToolText{{Type: "text", Text: `null`}}, want: `null`},
		{name: "no content", content: []storage.ToolText{}, wantErr: true},
		{name: "multiple items", content: []storage.ToolText{{Type: "text", Text: `{}`}, {Type: "text", Text: `{}`}}, wantErr: true},
		{name: "non-text content", content: []storage.ToolText{{Type: "image"}}, wantErr: true},
		{name: "invalid JSON", content: []storage.ToolText{{Type: "text", Text: `{not-json`}}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := extractSingleTextJSON(storage.ToolResult{Content: tc.content})
			if tc.wantErr {
				if err == nil {
					t.Fatal("accepted invalid tool result")
				}
				return
			}
			if err != nil || !bytes.Equal(raw, []byte(tc.want)) {
				t.Fatalf("raw=%q err=%v want=%q", raw, err, tc.want)
			}
		})
	}
}

func TestCallTaskToolWithGoalUsesPerRequestHeader(t *testing.T) {
	var observed []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/projects/tasks/conversations/conv/tools" {
			t.Errorf("path=%q", r.URL.Path)
		}
		observed = append(observed, r.Header.Values("X-Task-Goal")...)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[]}`))
	}))
	defer server.Close()
	client, err := New(server.URL, "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	goal := "  release  "
	if _, err := client.CallTaskToolWithGoal(context.Background(), "tasks", "conv", agent.Origin{}, &goal, "task_list", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CallTaskTool(context.Background(), "tasks", "conv", agent.Origin{}, "task_list", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	empty := ""
	if _, err := client.CallTaskToolWithGoal(context.Background(), "tasks", "conv", agent.Origin{}, &empty, "task_list", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 2 || observed[0] != "release" || observed[1] != "" {
		t.Fatalf("selected-goal request headers=%q, want normalized scope and explicit unscoped scope", observed)
	}
}

func TestCallTaskToolWithGoalDoesNotMutateSharedClient(t *testing.T) {
	var observed [][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observed = append(observed, r.Header.Values("X-Task-Goal"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[]}`))
	}))
	defer server.Close()
	client, err := New(server.URL, "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	first, second := "alpha", "beta"
	if _, err := client.CallTaskToolWithGoal(context.Background(), "tasks", "conv", agent.Origin{}, &first, "task_list", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CallTaskToolWithGoal(context.Background(), "tasks", "conv", agent.Origin{}, &second, "task_list", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 2 || len(observed[0]) != 1 || observed[0][0] != first || len(observed[1]) != 1 || observed[1][0] != second {
		t.Fatalf("request scopes=%q, want %q then %q", observed, first, second)
	}
}
