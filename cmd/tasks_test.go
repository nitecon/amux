package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestTasksCommandsRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_TASKS_TEST_KEY", "private-key")
	for _, name := range []string{"AMUX_AGENT_SESSION_ID", "AMUX_AGENT_INSTANCE_ID", "AMUX_GATEWAY_PROJECT"} {
		t.Setenv(name, "")
	}
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "alpha", ChannelName: "internal", RoomID: "fixture-room", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "private-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_TASKS_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	run := func(target any, args ...string) {
		t.Helper()
		out, _, err := runTextCommand(t, append([]string{"tasks"}, args...), "")
		if err != nil {
			t.Fatalf("tasks %v: %v", args, err)
		}
		if err = json.Unmarshal([]byte(out), target); err != nil {
			t.Fatalf("tasks %v printed %q: %v", args, out, err)
		}
	}

	var created storage.Task
	run(&created, "create", "--project", "alpha", "--specification", "Ship it", "--label", "os:linux", "Fixture task")
	if created.ID == "" || created.Title != "Fixture task" || created.Status != "todo" {
		t.Fatalf("created=%+v", created)
	}
	var listed []storage.TaskSummary
	run(&listed, "list", "--project", "alpha", "--status", "todo")
	if len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("listed=%+v", listed)
	}
	var comment storage.TaskComment
	run(&comment, "comment", "--project", "alpha", created.ID, "Looks right")
	if comment.Content != "Looks right" || comment.AuthorType != "user" {
		t.Fatalf("comment=%+v", comment)
	}
	var parked, resumed, closed storage.Task
	run(&parked, "park", "--project", "alpha", created.ID, "Pick a release window")
	if parked.Status != "user_review" {
		t.Fatalf("parked=%+v", parked)
	}
	run(&resumed, "resume", "--project", "alpha", created.ID)
	if resumed.Status != "todo" {
		t.Fatalf("resumed=%+v", resumed)
	}
	run(&closed, "close", "--project", "alpha", created.ID)
	if closed.Status != "done" {
		t.Fatalf("closed=%+v", closed)
	}
	var questions []storage.TaskQuestion
	run(&questions, "questions")
	if len(questions) != 0 {
		t.Fatalf("questions=%+v", questions)
	}
	var agents []storage.AgentPresence
	run(&agents, "agents", "--project", "alpha")

	// The same records are visible to the desktop's client.
	api, err := client.New(host.URL, "private-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	var shown storage.TaskDetail
	run(&shown, "get", "--project", "alpha", created.ID)
	detail, err := api.TaskDetail(t.Context(), "alpha", created.ID)
	if err != nil || detail.Task.Status != "done" || len(detail.Comments) == 0 || shown.Task.ID != detail.Task.ID || len(shown.Comments) != len(detail.Comments) {
		t.Fatalf("detail=%+v shown=%+v err=%v", detail, shown, err)
	}

	// An agent's open question is listed, answered once, and then gone.
	actor := &agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	reason, details := "user-directed", "Exercise answers"
	blocked, err := store.InsertTask(t.Context(), storage.TaskInsert{Project: "alpha", Title: "Blocked work", Reporter: actor.SessionID, RootReason: &reason, Details: &details}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.ApplyTaskTransition(t.Context(), "alpha", blocked.ID, "in_progress", actor, storage.TaskTransitionPolicy{}); err != nil {
		t.Fatal(err)
	}
	asked, err := store.AskTaskQuestion(t.Context(), "alpha", blocked.ID, "Which branch?", []string{"main"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	run(&questions, "questions")
	if len(questions) != 1 || questions[0].ID != asked.ID {
		t.Fatalf("questions=%+v", questions)
	}
	var answer storage.TaskComment
	run(&answer, "answer", asked.ID, "main")
	if answer.Content != storage.TaskAnswerComment(asked.Question, "main") {
		t.Fatalf("answer=%+v", answer)
	}
	run(&questions, "questions")
	if len(questions) != 0 {
		t.Fatalf("answered question still listed: %+v", questions)
	}

	if _, _, err = runTextCommand(t, []string{"tasks", "answer", "missing", "yes"}, ""); err == nil || !strings.Contains(err.Error(), "no open question") {
		t.Fatalf("answer missing question: %v", err)
	}
	if _, _, err = runTextCommand(t, []string{"tasks", "list"}, ""); err == nil {
		t.Fatal("list without a resolvable project succeeded")
	}
}

func TestTasksCommandsRefuseBoundWorker(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"AMUX_AGENT_SESSION_ID", "AMUX_AGENT_INSTANCE_ID"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("AMUX_AGENT_SESSION_ID", "")
			t.Setenv("AMUX_AGENT_INSTANCE_ID", "")
			t.Setenv(name, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
			_, _, err := runTextCommand(t, []string{"tasks", "list", "--project", "alpha"}, "")
			if err == nil || !strings.Contains(err.Error(), "not available in a bound Amux worker") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}
