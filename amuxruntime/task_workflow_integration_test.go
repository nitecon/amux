package amuxruntime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/taskplatform"
)

func newTaskWorkflowClient(t *testing.T, store *storage.Store) *gatewayclient.Client {
	t.Helper()
	handler, err := server.NewHandler(store, "workflow-fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	client, err := gatewayclient.New(host.URL, "workflow-fixture-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func requireHTTPErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var response *gatewayclient.HTTPError
	if !errors.As(err, &response) || response.Status != http.StatusConflict || response.Code != code {
		t.Fatalf("expected HTTP 409 %s, got %v", code, err)
	}
}

func TestGatewayTaskWorkflowPreservesNativeLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "workflow.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	checkout := filepath.Join(t.TempDir(), "checkout")
	if err := os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	submissionFixtureGit(t, checkout, "init", "--initial-branch=main", "--template=")
	submissionFixtureGit(t, checkout, "remote", "add", "origin", "https://github.com/example/task-workflow-fixture.git")
	identity, err := projectid.Resolve(ctx, checkout)
	if err != nil || identity.Upstream == "" {
		t.Fatalf("resolve test checkout binding: identity=%+v err=%v", identity, err)
	}
	remote := identity.Upstream
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	client := newTaskWorkflowClient(t, store)
	linux := &agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	windowsOrigin := &agent.Origin{SessionID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", InstanceID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Provider: "codex", OS: "windows"}
	goal := "release"

	labels, err := taskplatform.LabelsWithOS(nil, "linux")
	if err != nil {
		t.Fatal(err)
	}
	rootReason, specification := "user-directed", "Verify native task workflow"
	raw, err := client.TaskCreate(ctx, "demo", gatewayclient.TaskCreateInput{
		Title: "Workflow fixture", RootReason: &rootReason, Specification: &specification, Labels: labels,
	}, linux, &goal)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var task storage.Task
	if err := json.Unmarshal(raw, &task); err != nil || task.Goal == nil || *task.Goal != goal || task.OwnerOrigin == nil {
		t.Fatalf("create result: %s %v", raw, err)
	}
	taskID := task.ID

	if _, err := client.TaskUpdate(ctx, "demo", taskID, storage.TaskWorkflowUpdate{Status: "in_progress"}, linux, &goal); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := client.ReportTaskStarted(ctx, "demo", taskID, linux); err != nil {
		t.Fatalf("started: %v", err)
	}
	rank := int64(-7)
	if _, err := client.TaskUpdate(ctx, "demo", taskID, storage.TaskWorkflowUpdate{TaskMetadataUpdate: storage.TaskMetadataUpdate{Rank: &rank}}, linux, &goal); err != nil {
		t.Fatalf("rank: %v", err)
	}
	windows := "windows"
	if _, err := client.SetTaskOS(ctx, "demo", taskID, &windows, *linux, &goal); err != nil {
		t.Fatalf("set OS: %v", err)
	}
	detail, err := store.Task(ctx, "demo", taskID)
	if err != nil || detail.Task.Status != "todo" || detail.Task.OwnerOrigin != nil || detail.Task.Rank != -7 {
		t.Fatalf("set OS did not release incompatible owner: %+v %v", detail, err)
	}
	reported := false
	for _, comment := range detail.Comments {
		if strings.Contains(comment.Content, "execution started") && comment.Origin != nil && comment.Author == comment.Origin.SessionID {
			reported = true
		}
	}
	if !reported {
		t.Fatal("started did not record native execution report")
	}
	if _, err := client.SetTaskOS(ctx, "demo", taskID, nil, *linux, &goal); err == nil {
		t.Fatal("former owner retag unexpectedly succeeded")
	}

	if _, err := client.TaskUpdate(ctx, "demo", taskID, storage.TaskWorkflowUpdate{Status: "in_progress"}, windowsOrigin, &goal); err != nil {
		t.Fatalf("Windows claim: %v", err)
	}
	if _, err := client.SetTaskOS(ctx, "demo", taskID, nil, *windowsOrigin, &goal); err != nil {
		t.Fatalf("Windows clear OS: %v", err)
	}
	_, err = client.TaskUpdate(ctx, "demo", taskID, storage.TaskWorkflowUpdate{Status: "done"}, windowsOrigin, &goal)
	requireHTTPErrorCode(t, err, "task_confirmation_required")
	software := "software"
	if _, err := client.TaskConfirm(ctx, "demo", taskID, &software, nil, windowsOrigin); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if _, err := client.TaskConfirm(ctx, "demo", taskID, nil, json.RawMessage(`["cmd/main.go"]`), windowsOrigin); err != nil {
		t.Fatalf("changeset: %v", err)
	}
	raw, err = client.TaskRead(ctx, "demo", taskID, 1)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if err := json.Unmarshal(raw, &task); err != nil || task.ID != taskID || task.Status != "done" || len(task.Changeset) != 1 {
		t.Fatalf("completed task: %s %v", raw, err)
	}
}

func TestGatewayTaskCancellationPreservesReportAndReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "cancel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	actor := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "antigravity", OS: "linux"}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Cancel via gateway", Reporter: "user"}, &actor)
	if err != nil {
		t.Fatal(err)
	}
	client := newTaskWorkflowClient(t, store)

	_, err = client.TaskCancel(ctx, "demo", task.ID, "Stop now", nil, &actor)
	requireHTTPErrorCode(t, err, "changeset_confirmation_required")
	result, err := client.TaskCancel(ctx, "demo", task.ID, "Stop now", json.RawMessage(`null`), &actor)
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if result.Task == nil || result.Cancellation == nil || result.Task.Status != "cancelled" || result.Cancellation.ExecutorStopConfirmed || result.Cancellation.ReporterOrigin != actor || result.Cancellation.PriorOwnerOrigin == nil || *result.Cancellation.PriorOwnerOrigin != actor {
		t.Fatalf("cancellation acknowledgement: %+v", result)
	}
	if _, err := client.TaskCancel(ctx, "demo", task.ID, "Stop now", nil, &actor); err != nil {
		t.Fatalf("same cancellation replay without changeset: %v", err)
	}
	events, err := store.TaskEvents(ctx, storage.EventQuery{TaskID: &task.ID})
	if err != nil || len(events) != 2 {
		t.Fatalf("replay changed lifecycle history: %+v %v", events, err)
	}
	report, err := client.TaskCancellation(ctx, "demo", task.ID)
	if err != nil {
		t.Fatalf("read cancellation: %v", err)
	}
	if report.TaskID != task.ID || report.Reason != "Stop now" || report.ExecutorStopConfirmed {
		t.Fatalf("read cancellation changed report: %+v", report)
	}
}
