package amuxruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/conversation"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
	"github.com/nitecon/amux/worker"
)

func TestEnrolledTaskHandoffPreloadsHistoryAndFencesPreviousDevice(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	profile := t.TempDir()
	const project = "paired-handoff"
	repository := "github.com/example/paired-handoff"
	serverStore, err := storage.Open(ctx, filepath.Join(profile, "application.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err := serverStore.InsertProject(ctx, storage.Project{Ident: project, ChannelName: "internal", Kind: "repo", CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	if err := serverStore.Close(); err != nil {
		t.Fatal(err)
	}
	address, stop := startServerCommand(t, "--profile", profile, "--profile-tls-name", "127.0.0.1",
		"--secure-instance-id", uuid.NewString(), "--listen", "127.0.0.1:0", "--discovery-bind", "127.0.0.1:0")
	defer stop()
	endpoint := "https://" + address
	var key bytes.Buffer
	if err := run(ctx, []string{"server", "peering-key", "--profile", profile}, &key, io.Discard, os.Getenv); err != nil {
		t.Fatal(err)
	}
	enroll := func() (*gatewayclient.Client, string, string) {
		t.Helper()
		peer, err := storage.PairRemote(ctx, t.TempDir(), endpoint, strings.TrimSpace(key.String()))
		if err != nil {
			t.Fatal(err)
		}
		client, err := gatewayclient.NewEnrolledFromManifest(endpoint, peer.ProfilePath)
		if err != nil {
			t.Fatal(err)
		}
		return client, peer.Profile.NodeID, peer.ProfilePath
	}
	sender, sourceMachine, sourceProfile := enroll()
	receiver, targetMachine, _ := enroll()
	if sourceMachine == targetMachine {
		t.Fatal("fixture enrolled only one machine")
	}
	source := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	target := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "windows"}
	register := func(client *gatewayclient.Client, origin agent.Origin, machine string) *agent.Registered {
		t.Helper()
		slot := 1
		target, err := client.RegisterTarget(ctx, project, storage.TargetRegistration{
			Slot: &slot, Origin: origin, Generation: origin.InstanceID, CanonicalRemote: &repository,
		})
		if err != nil || target.Agent == nil || target.Agent.MachineID != machine {
			t.Fatalf("registration on %s: %+v, %v", machine, target, err)
		}
		return target.Agent
	}
	sourceAgent := register(sender, source, sourceMachine)
	targetAgent := register(receiver, target, targetMachine)
	if _, err := receiver.ReportPresence(ctx, storage.PresenceReport{Source: "receiver", Sequence: 1, Agents: []storage.PresenceAgent{
		{ProjectIdent: project, Origin: target, Generation: &target.InstanceID, AutoAssign: true, ExecutionIdle: true, ReviewContextClear: true},
	}}); err != nil {
		t.Fatal(err)
	}
	task, err := sender.CreateTask(ctx, project, gatewayclient.TaskCreateInput{Title: "Preserve the paired work"})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := sender.CreateConversation(ctx, project, task.ID, source)
	if err != nil || thread.ID != task.ID {
		t.Fatalf("original task thread: %+v %v", thread, err)
	}
	sourceRun := storage.WorkerRun{Project: project, ConversationID: task.ID, Owner: source, ThreadGeneration: thread.Generation}
	if _, err := sender.Publish(ctx, sourceRun, storage.WorkerOutboxEntry{Kind: "bind", Payload: json.RawMessage(`{"native_session_id":"source-provider-thread"}`)}); err != nil {
		t.Fatal(err)
	}
	oldEvent := conversation.Event{Kind: "text_delta", SessionID: "source-provider-thread", Text: "original enrolled device history"}
	eventID := uuid.NewString()
	if _, err := sender.AppendConversation(ctx, project, task.ID, source, conversation.Append{ID: eventID, Generation: thread.Generation, Event: oldEvent}); err != nil {
		t.Fatal(err)
	}

	origin, from := t.TempDir(), t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	branch := "amux/" + task.ID
	remoteURL := "https://" + repository + ".git"
	submissionFixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
	submissionFixtureGit(t, from, "init", "--initial-branch=main")
	submissionFixtureGit(t, from, "config", "url."+filepath.ToSlash(origin)+".insteadOf", remoteURL)
	submissionFixtureGit(t, from, "remote", "add", "origin", remoteURL)
	submissionFixtureGit(t, from, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "base")
	submissionFixtureGit(t, from, "push", "origin", "main")
	submissionFixtureGit(t, from, "checkout", "-b", branch)
	// Keep the marker byte-exact even when the recipient checks out CRLF text.
	const marker = "published task edit for receiver"
	if err := os.WriteFile(filepath.Join(from, "handoff-marker.txt"), []byte(marker), 0600); err != nil {
		t.Fatal(err)
	}
	submissionFixtureGit(t, from, "add", "handoff-marker.txt")
	submissionFixtureGit(t, from, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-m", "Publish handoff edit")
	publishedCommit := submissionFixtureGit(t, from, "rev-parse", "HEAD")
	submissionFixtureGit(t, from, "push", "--set-upstream", "origin", branch)
	binding := storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true}
	if _, err := sender.BindTaskCheckout(ctx, project, task.ID, binding, source); err != nil {
		t.Fatal(err)
	}
	preview, err := sender.PreviewTaskHandoff(ctx, project, task.ID, targetAgent.ID, from, "handoff instructions for the Windows role", source)
	if err != nil {
		t.Fatal(err)
	}
	preview.Proof.Confirmed = true
	assertManagedMCPHandoffStage(t, ctx, sender, sourceProfile, from, sourceRun, *preview)
	if _, err := sender.ConfirmTaskHandoff(ctx, project, task.ID, from, *preview, source); err != nil {
		t.Fatal(err)
	}
	adopted, err := receiver.AdoptWorkerTask(ctx, project, task.ID, target, nil)
	if err != nil || adopted == nil || adopted.Conversation.ID != task.ID || adopted.Conversation.Owner != target {
		t.Fatalf("new device adoption: %+v %v", adopted, err)
	}
	// Replay over the receiver connection checks author identity and the server watermark.
	var originalFound bool
	if err := receiver.ReplayConversation(ctx, adopted.Conversation, 0, func(event storage.ConversationEvent) error {
		if event.ID == eventID {
			originalFound = event.Event.Text == oldEvent.Text && event.Author != nil && event.Author.AgentID == sourceAgent.ID
		}
		return nil
	}); err != nil || !originalFound {
		t.Fatalf("author and event from original device missing: %v", err)
	}

	to := filepath.Join(t.TempDir(), "receiver")
	submissionFixtureGit(t, filepath.Dir(to), "clone", origin, to)
	submissionFixtureGit(t, to, "config", "url."+filepath.ToSlash(origin)+".insteadOf", remoteURL)
	submissionFixtureGit(t, to, "remote", "set-url", "origin", remoteURL)
	submissionFixtureGit(t, to, "config", "core.autocrlf", "true")
	journal, err := storage.Open(ctx, filepath.Join(t.TempDir(), "worker.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if err := journal.SaveWorkerRun(ctx, storage.WorkerRun{ID: adopted.RunID, Server: endpoint, Project: project, ConversationID: task.ID, Directory: to, Owner: target, ThreadGeneration: thread.Generation}); err != nil {
		t.Fatal(err)
	}
	prompt := make(chan string, 1)
	workerCtx, stopWorker := context.WithCancel(ctx)
	done := make(chan error, 1)
	joined := make(chan struct{})
	defer func() {
		stopWorker()
		<-joined
	}()
	go func() {
		defer close(joined)
		done <- worker.Run(workerCtx, worker.Config{Store: journal, Client: receiver, RunID: adopted.RunID,
			Open: func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
				if filepath.Base(run.Directory) != task.ID || run.Owner.InstanceID == target.InstanceID || run.NativeSessionID != "" {
					return nil, errors.New("handoff did not open a fresh provider in the managed task checkout")
				}
				for _, expected := range []struct {
					args []string
					want string
				}{
					{[]string{"symbolic-ref", "--short", "HEAD"}, branch},
					{[]string{"rev-parse", "HEAD"}, publishedCommit},
				} {
					value, err := projectid.ObserveGit(ctx, run.Directory, expected.args...)
					if err != nil || strings.TrimSpace(value) != expected.want {
						return nil, fmt.Errorf("receiver Git %v = %q, want %q: %v", expected.args, value, expected.want, err)
					}
				}
				common, err := projectid.ObserveGit(ctx, run.Directory, "rev-parse", "--path-format=absolute", "--git-common-dir")
				common = strings.TrimSpace(common)
				if err != nil || !testfixture.SameDirectory(common, filepath.Join(to, ".git")) || testfixture.SameDirectory(common, filepath.Join(from, ".git")) {
					return nil, fmt.Errorf("receiver task checkout belongs to the wrong clone: %q: %v", common, err)
				}
				contents, err := os.ReadFile(filepath.Join(run.Directory, "handoff-marker.txt"))
				if err != nil || string(contents) != marker {
					return nil, fmt.Errorf("receiver task edit = %q: %v", contents, err)
				}
				if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "receiver-provider-thread"}); err != nil {
					return nil, err
				}
				return &enrolledHandoffProvider{prompt: prompt}, nil
			}})
	}()
	select {
	case err := <-done:
		t.Fatalf("receiver stopped before the preloaded prompt: %v", err)
	case text := <-prompt:
		if !strings.Contains(text, oldEvent.Text) || !strings.Contains(text, "handoff instructions for the Windows role") {
			t.Fatalf("new provider did not receive previous context: %s", text)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	current, err := receiver.Conversation(ctx, project, task.ID)
	if err != nil || current.ID != thread.ID || current.Owner.SessionID != target.SessionID || current.Owner.InstanceID == target.InstanceID {
		t.Fatalf("rotated execution: %+v %v", current, err)
	}
	// Deny both the original execution and the original device impersonating the successor.
	rejected := func(err error) bool {
		var response *gatewayclient.HTTPError
		return errors.As(err, &response) && (response.Status == http.StatusForbidden || response.Status == http.StatusConflict)
	}
	if _, err := sender.AppendConversation(ctx, project, task.ID, source, conversation.Append{ID: uuid.NewString(), Generation: current.Generation, Event: oldEvent}); !rejected(err) {
		t.Fatalf("expected the original execution to be fenced: %v", err)
	}
	if _, err := sender.AppendConversation(ctx, project, task.ID, current.Owner, conversation.Append{
		ID: uuid.NewString(), Generation: current.Generation, Event: conversation.Event{Kind: "text_delta", SessionID: "receiver-provider-thread", Text: "foreign device"},
	}); !rejected(err) {
		t.Fatalf("expected impersonation by the old device to be rejected: %v", err)
	}
	if _, err := receiver.AppendConversation(ctx, project, task.ID, current.Owner, conversation.Append{
		ID: uuid.NewString(), Generation: current.Generation, Event: conversation.Event{Kind: "text_delta", SessionID: "receiver-provider-thread", Text: "successor progress"},
	}); err != nil {
		t.Fatalf("rotated execution could not append: %v", err)
	}
	stopWorker()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type enrolledHandoffProvider struct{ prompt chan<- string }

func (*enrolledHandoffProvider) Done() <-chan struct{} { return nil }
func (*enrolledHandoffProvider) Err() error            { return nil }
func (p *enrolledHandoffProvider) Prompt(ctx context.Context, text string) (string, error) {
	p.prompt <- text
	<-ctx.Done()
	return "", ctx.Err()
}
func (*enrolledHandoffProvider) ResolvePermission(context.Context, string, string) error { return nil }
func (*enrolledHandoffProvider) Close() error                                            { return nil }

func assertManagedMCPHandoffStage(t *testing.T, ctx context.Context, client *gatewayclient.Client, profile, directory string, run storage.WorkerRun, request gatewayclient.TaskHandoffRequest) {
	t.Helper()
	journal := filepath.Join(t.TempDir(), "workers.db")
	if err := config.SaveClient(filepath.Join(os.Getenv("HOME"), ".amux", "config.yaml"), config.Client{EnrolledProfile: profile, WorkerJournal: journal}); err != nil {
		t.Fatal(err)
	}

	store, err := storage.Open(ctx, journal)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	run.ID, run.Server, run.Directory = uuid.NewString(), client.Endpoint(), directory
	if err := store.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	args := []string{"--project", run.Project, "--conversation", run.ConversationID, "--directory", directory,
		"--session", run.Owner.SessionID, "--instance", run.Owner.InstanceID, "--provider", run.Owner.Provider, "--os", run.Owner.OS,
		"--worker-journal", journal, "--worker-run", run.ID}
	call, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "task_reassign", "arguments": map[string]any{"id": run.ConversationID, "handoff": request}}})
	if err != nil {
		t.Fatal(err)
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"handoff-fixture","version":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" + string(call) + "\n"
	callMCP := func(args []string) storage.ToolResult {
		t.Helper()
		var output, stderr bytes.Buffer
		if err := runMCP(t, ctx, args, io.NopCloser(strings.NewReader(input)), &output, &stderr, os.Getenv); err != nil {
			t.Fatalf("managed MCP: %v, %s", err, stderr.String())
		}
		for line := range strings.SplitSeq(strings.TrimSpace(output.String()), "\n") {
			var response struct {
				ID     int
				Result *storage.ToolResult
			}
			if err := json.Unmarshal([]byte(line), &response); err == nil && response.ID == 2 && response.Result != nil {
				return *response.Result
			}
		}
		t.Fatalf("task_reassign returned no result: %s", output.String())
		return storage.ToolResult{}
	}
	stale := append([]string(nil), args...)
	stale[9] = uuid.NewString()
	if result := callMCP(stale); !result.IsError {
		t.Fatalf("stale execution could stage handoff: %+v", result)
	}
	dirty := filepath.Join(directory, "unpublished.txt")
	if err := os.WriteFile(dirty, []byte("unexpected change"), 0600); err != nil {
		t.Fatal(err)
	}
	if result := callMCP(args); !result.IsError {
		t.Fatalf("dirty checkout could stage handoff: %+v", result)
	}
	if err := os.Remove(dirty); err != nil {
		t.Fatal(err)
	}
	if staged, err := store.WorkerHandoff(ctx, run.ID); err != nil || staged != nil {
		t.Fatalf("invalid requests stored an intent: %+v, %v", staged, err)
	}
	for range 2 {
		result := callMCP(args)
		var accepted worker.HandoffAcceptance
		if result.IsError || len(result.Content) != 1 || json.Unmarshal([]byte(result.Content[0].Text), &accepted) != nil ||
			accepted.Status != "accepted_pending" || accepted.TaskID != run.ConversationID || accepted.OperationID != request.Proof.OperationID {
			t.Fatalf("handoff staging result: %+v", result)
		}
	}
	staged, err := store.WorkerHandoff(ctx, run.ID)
	if err != nil || staged == nil || staged.OperationID != request.Proof.OperationID {
		t.Fatalf("durable handoff intent: %+v, %v", staged, err)
	}
	task, err := client.Task(ctx, run.Project, run.ConversationID)
	if err != nil || task.Handoff != nil || task.OwnerOrigin == nil || *task.OwnerOrigin != run.Owner {
		t.Fatalf("handoff settled before the worker finished: %+v, %v", task, err)
	}
}
