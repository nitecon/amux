package amuxruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/gatewayclient"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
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
	enroll := func() (*gatewayclient.Client, string) {
		t.Helper()
		peer, err := storage.PairRemote(ctx, t.TempDir(), endpoint, strings.TrimSpace(key.String()))
		if err != nil {
			t.Fatal(err)
		}
		client, err := gatewayclient.NewEnrolledFromManifest(endpoint, peer.ProfilePath)
		if err != nil {
			t.Fatal(err)
		}
		return client, peer.Profile.NodeID
	}
	sender, sourceMachine := enroll()
	receiver, targetMachine := enroll()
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
