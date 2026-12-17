package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	server "github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestPublishedTaskHandoffRoundTripWithLargeHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	repository := "github.com/example/portable"
	if err := store.InsertProject(ctx, storage.Project{Ident: "portable", ChannelName: "internal", Kind: "repo", CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	remote := httptest.NewServer(handler)
	defer remote.Close()
	client, err := New(remote.URL, "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	linux := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	windows := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "windows"}
	// The recipient restarted many times before its current instance; that
	// history must not reach the preview or make the recipient ambiguous.
	const restarts = 128
	for sequence := int64(1); sequence <= restarts; sequence++ {
		earlier := windows
		earlier.InstanceID = uuid.NewString()
		if _, err := store.RegisterTarget(ctx, "portable", storage.TargetRegistration{Origin: earlier, Generation: earlier.InstanceID, CanonicalRemote: &repository}, time.Now().Add(-5*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: windows.SessionID, Sequence: sequence, Agents: []storage.PresenceAgent{
			{ProjectIdent: "portable", Origin: earlier, AutoAssign: true, ExecutionIdle: true, ReviewContextClear: true, Generation: &earlier.InstanceID},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, owner := range []agent.Origin{linux, windows} {
		if _, err := client.RegisterTarget(ctx, "portable", storage.TargetRegistration{Origin: owner, Generation: owner.InstanceID, CanonicalRemote: &repository}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: owner.SessionID, Sequence: restarts + 1, Agents: []storage.PresenceAgent{
			{ProjectIdent: "portable", Origin: owner, AutoAssign: true, ExecutionIdle: true, ReviewContextClear: true, Generation: &owner.InstanceID},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if current, err := client.Presence(ctx, "portable"); err != nil || len(current) != 2 {
		t.Fatalf("presence with restart history = %d rows, %v", len(current), err)
	}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "portable", Title: "Portable task", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, "portable", task.ID, "in_progress", &linux); err != nil {
		t.Fatal(err)
	}
	thread, err := client.CreateConversation(ctx, "portable", task.ID, linux)
	if err != nil || thread.ID != task.ID {
		t.Fatalf("canonical thread: %+v %v", thread, err)
	}
	originalRun, err := client.AdoptWorkerTask(ctx, "portable", task.ID, linux, nil)
	if err != nil || originalRun == nil {
		t.Fatalf("Linux could not adopt original assignment: %+v %v", originalRun, err)
	}
	bearer := auth.WithPrincipal(ctx, auth.BearerPrincipal)
	if _, err := store.BindConversationSessionWithPrincipal(bearer, "portable", task.ID, "linux-thread", &linux, auth.BearerPrincipal); err != nil {
		t.Fatal(err)
	}
	original := conversation.Event{Kind: "assistant_text", SessionID: "linux-thread", Text: "Prior work is here."}
	eventID := uuid.NewString()
	if _, err := store.AppendConversationEvent(bearer, "portable", task.ID, eventID, original, &linux); err != nil {
		t.Fatal(err)
	}

	origin, checkout := t.TempDir(), t.TempDir()
	branch := "amux/" + task.ID
	git := func(directory string, args ...string) string {
		command := exec.CommandContext(ctx, "git", append([]string{"-C", directory}, args...)...)
		data, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, data)
		}
		return strings.TrimSpace(string(data))
	}
	git(origin, "init", "--bare", "--initial-branch=main")
	git(checkout, "init", "--initial-branch=main")
	git(checkout, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "https://"+repository)
	git(checkout, "remote", "add", "origin", "https://"+repository)
	git(checkout, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "base")
	git(checkout, "push", "origin", "main")
	git(checkout, "checkout", "-b", branch)
	git(checkout, "push", "--set-upstream", "origin", branch)
	binding := storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true}
	if _, err := client.BindTaskCheckout(ctx, "portable", task.ID, binding, linux); err != nil {
		t.Fatal(err)
	}

	// Legal individual comments can together exceed the client's 5 MiB limit.
	// The handoff needs the current revision and owner, not this history.
	for range 96 {
		if _, err := store.AddTaskComment(ctx, "portable", task.ID, "user", "user", strings.Repeat("x", 65536), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	taskURL := "/v1/projects/portable/tasks/" + task.ID
	for _, path := range []string{taskURL, taskURL + "?comments=0", taskURL + "/checkout-binding", "/v1/projects", "/v1/projects/portable/task-targets", "/v1/projects/portable/worker-presence"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer fixture")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: HTTP %d", path, response.Code)
		}
		size := response.Body.Len()
		t.Logf("GET %s: %d response bytes", path, size)
		if path == taskURL {
			if size <= 5<<20 {
				t.Fatalf("comment history did not exceed the wire limit: %d bytes", size)
			}
		} else if size > 32<<10 {
			t.Fatalf("preview response grew with historical records: GET %s: %d bytes", path, size)
		}
	}
	if _, err := client.TaskDetail(ctx, "portable", task.ID); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("full task history error = %v; want %v", err, ErrResponseTooLarge)
	}

	preview, err := client.PreviewTaskHandoff(ctx, "portable", task.ID, windows.SessionID, checkout, "Run on Windows.", linux)
	if err != nil {
		t.Fatal(err)
	}
	preview.Proof.Confirmed = true
	dirty := filepath.Join(checkout, "unpublished")
	if err := os.WriteFile(dirty, []byte("keep this work"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ConfirmTaskHandoff(ctx, "portable", task.ID, checkout, *preview, linux); err == nil {
		t.Fatal("dirty checkout transferred ownership")
	}
	if err := os.Remove(dirty); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddTaskComment(ctx, "portable", task.ID, "user", "user", "Revision changed.", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ConfirmTaskHandoff(ctx, "portable", task.ID, checkout, *preview, linux); err == nil {
		t.Fatal("superseded task revision transferred ownership")
	}
	preview, err = client.PreviewTaskHandoff(ctx, "portable", task.ID, windows.SessionID, checkout, "Run on Windows.", linux)
	if err != nil {
		t.Fatal(err)
	}
	preview.Proof.Confirmed = true
	first, err := client.ConfirmTaskHandoff(ctx, "portable", task.ID, checkout, *preview, linux)
	if err != nil || first.OwnerOrigin == nil || *first.OwnerOrigin != windows || first.Handoff == nil || first.Handoff.Instructions != "Run on Windows." {
		t.Fatalf("Windows handoff: %+v %v", first, err)
	}
	if _, err := store.AppendConversationEvent(bearer, "portable", thread.ID, uuid.NewString(), original, &linux); !errors.Is(err, storage.ErrTaskOwnership) {
		t.Fatalf("prior writer was not fenced: %v", err)
	}
	replay, err := client.ConfirmTaskHandoff(ctx, "portable", task.ID, checkout, *preview, linux)
	if err != nil || replay.Handoff == nil || *replay.Handoff != *first.Handoff {
		t.Fatalf("same handoff did not replay its receipt: %+v %v", replay, err)
	}
	adopted, err := client.AdoptWorkerTask(ctx, "portable", task.ID, windows, nil)
	if err != nil || adopted == nil || adopted.Conversation.ID != thread.ID {
		t.Fatalf("Windows could not adopt existing task thread: %+v %v", adopted, err)
	}

	other := filepath.Join(t.TempDir(), "second-clone")
	git(filepath.Dir(other), "clone", origin, other)
	git(other, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "https://"+repository)
	git(other, "remote", "set-url", "origin", "https://"+repository)
	git(other, "checkout", "--track", "origin/"+branch)
	linuxReturn := linux
	linuxReturn.InstanceID = uuid.NewString()
	if _, err := client.RegisterTarget(ctx, "portable", storage.TargetRegistration{Origin: linuxReturn, Generation: linuxReturn.InstanceID, CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: linux.SessionID, Sequence: restarts + 2, Agents: []storage.PresenceAgent{
		{ProjectIdent: "portable", Origin: linuxReturn, AutoAssign: true, ExecutionIdle: true, Generation: &linuxReturn.InstanceID},
	}}); err != nil {
		t.Fatal(err)
	}
	returnTrip, err := client.PreviewTaskHandoff(ctx, "portable", task.ID, linuxReturn.SessionID, other, "Checks passed.", windows)
	if err != nil {
		t.Fatal(err)
	}
	returnTrip.Proof.Confirmed = true
	final, err := client.ConfirmTaskHandoff(ctx, "portable", task.ID, other, *returnTrip, windows)
	if err != nil || final.ID != task.ID || final.OwnerOrigin == nil || *final.OwnerOrigin != linuxReturn ||
		final.Handoff.PublishedCommit != first.Handoff.PublishedCommit {
		t.Fatalf("Linux return handoff: %+v %v", final, err)
	}
	returnRun, err := client.AdoptWorkerTask(ctx, "portable", task.ID, linuxReturn, nil)
	if err != nil || returnRun == nil || returnRun.RunID == originalRun.RunID || returnRun.Conversation.ID != thread.ID {
		t.Fatalf("return handoff tried to reopen the retired Linux run: %+v %v", returnRun, err)
	}
	if _, err := store.AppendConversationEvent(bearer, "portable", thread.ID, uuid.NewString(), original, &linux); !errors.Is(err, storage.ErrTaskOwnership) {
		t.Fatalf("the original Linux instance became writable on return: %v", err)
	}
	events, err := store.ConversationEvents(ctx, "portable", thread.ID, 0, 100)
	if err != nil || len(events) < 1 || events[0].ID != eventID || events[0].Event.Text != original.Text || events[0].Event.SessionID != original.SessionID {
		t.Fatalf("task history was not preserved: %+v %v", events, err)
	}
}

func TestHandoffPreviewReportsPresenceFacts(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	repository := "github.com/example/portable"
	if err := store.InsertProject(ctx, storage.Project{Ident: "portable", ChannelName: "internal", Kind: "repo", CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := New(host.URL, "fixture", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	recipient := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "linux"}
	if _, err := client.RegisterTarget(ctx, "portable", storage.TargetRegistration{Origin: recipient, Generation: recipient.InstanceID, CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	taskGoal, otherGoal := "goal-a", "goal-b"
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "portable", Title: "Task", Reporter: "test", Goal: &taskGoal}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, "portable", task.ID, "in_progress", &owner); err != nil {
		t.Fatal(err)
	}
	binding := storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: "amux/" + task.ID, Prefix: "amux/", DefaultBranch: "main", Published: true}
	if _, err := store.BindTaskCheckout(ctx, "portable", task.ID, binding, &owner); err != nil {
		t.Fatal(err)
	}
	preview := func(recipientID string, want ...string) {
		t.Helper()
		_, err := client.PreviewTaskHandoff(ctx, "portable", task.ID, recipientID, t.TempDir(), "", owner)
		if err == nil {
			t.Fatal("unexpected successful preview")
		}
		for _, part := range want {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q lacks %q", err, part)
			}
		}
	}
	preview(recipient.SessionID, recipient.SessionID, recipient.InstanceID, "no matching presence")
	report := func(seq int64, p storage.PresenceAgent) {
		t.Helper()
		if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: recipient.SessionID, Sequence: seq, Agents: []storage.PresenceAgent{p}}); err != nil {
			t.Fatal(err)
		}
	}
	report(1, storage.PresenceAgent{ProjectIdent: "portable", Origin: recipient, Busy: true})
	preview(recipient.SessionID, "state=busy", "busy=true", "draft=false", "auto_assign=false", `task_goal="goal-a"`, `presence_goal=<none>`)
	report(2, storage.PresenceAgent{ProjectIdent: "portable", Origin: recipient, AutoAssign: true, ExecutionIdle: true, Goal: &otherGoal})
	preview(recipient.SessionID, "state=idle", "busy=false", "auto_assign=true", `task_goal="goal-a"`, `presence_goal="goal-b"`)
	preview(uuid.NewString(), "recipient is unavailable, incompatible, or not registered for the project")
}
