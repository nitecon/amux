package amuxruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/conversation"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worktrees"
)

func TestTasksReassignCLITransfersTaskToRegisteredRecipient(t *testing.T) {
	testTasksReassignCLI(t, false)
}

// A busy recipient is not refused: the task queues for its session.
func TestTasksReassignCLIQueuesTaskForBusyRecipient(t *testing.T) {
	testTasksReassignCLI(t, true)
}

func testTasksReassignCLI(t *testing.T, recipientBusy bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	base := t.TempDir()
	checkout := filepath.Join(base, "checkout")
	if err := os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	submissionFixtureGit(t, checkout, "init", "--initial-branch=main", "--template=")
	submissionFixtureGit(t, checkout, "config", "user.name", "Reassignment Fixture")
	submissionFixtureGit(t, checkout, "config", "user.email", "fixture@example.invalid")
	const canonicalRemote = "github.com/example/reassignment-fixture"
	if err := os.WriteFile(filepath.Join(checkout, "README"), []byte("fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	submissionFixtureGit(t, checkout, "add", "README")
	submissionFixtureGit(t, checkout, "commit", "-m", "fixture")
	submissionFixtureGit(t, checkout, "remote", "add", "origin", "https://"+canonicalRemote+".git")
	gitOrigin := filepath.Join(base, "origin.git")
	submissionFixtureGit(t, base, "init", "--bare", "--initial-branch=main", gitOrigin)
	submissionFixtureGit(t, checkout, "config", "url."+filepath.ToSlash(gitOrigin)+".insteadOf", "https://"+canonicalRemote+".git")
	submissionFixtureGit(t, checkout, "push", "origin", "main")

	store, err := storage.Open(ctx, filepath.Join(base, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	remote := canonicalRemote
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	actor := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	recipient := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Transfer this task", Reporter: "fixture", Labels: []string{"keep:fixture", "os:linux"}}, &actor)
	if err != nil {
		t.Fatal(err)
	}
	task, err = store.TransitionTask(ctx, "demo", task.ID, "in_progress", &actor)
	if err != nil {
		t.Fatal(err)
	}
	branch := "amux/" + task.ID
	submissionFixtureGit(t, checkout, "checkout", "-b", branch)
	submissionFixtureGit(t, checkout, "push", "--set-upstream", "origin", branch)
	submissionFixtureGit(t, checkout, "checkout", "main")
	taskCheckout := filepath.Join(base, "worktrees", "demo", task.ID)
	lease, err := worktrees.New(checkout).EnsureTaskCheckout(ctx, worktrees.TaskCheckoutRequest{
		Path: taskCheckout, Branch: branch, BaseBranch: "main", Published: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BindTaskCheckout(ctx, "demo", task.ID, storage.TaskCheckoutBinding{
		Repository: remote, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true,
	}, &actor); err != nil {
		t.Fatal(err)
	}
	generation := uuid.NewString()
	api, err := server.NewHandler(store, "reassign-e2e-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(api)
	t.Cleanup(host.Close)
	client, err := gatewayclient.New(host.URL, "reassign-e2e-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	registered, err := client.RegisterTarget(ctx, "demo", storage.TargetRegistration{
		Origin: recipient, Generation: generation, CanonicalRemote: &remote,
	})
	if err != nil {
		t.Fatal(err)
	}
	if registered.Target.Origin != recipient || registered.Target.Generation != generation {
		t.Fatalf("registered target identity=%+v", registered.Target)
	}
	if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: "recipient", Sequence: 1,
		Agents: []storage.PresenceAgent{{ProjectIdent: "demo", Origin: recipient, Generation: &generation, Busy: recipientBusy, AutoAssign: !recipientBusy, ExecutionIdle: !recipientBusy}}}); err != nil {
		t.Fatal(err)
	}
	if recipientBusy {
		current, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Recipient's current work", Reporter: "fixture"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.TransitionTask(ctx, "demo", current.ID, "in_progress", &recipient); err != nil {
			t.Fatal(err)
		}
	}

	thread, err := client.CreateConversation(ctx, "demo", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(base, "workers.db")
	workerStore, err := storage.Open(ctx, journal)
	if err != nil {
		t.Fatal(err)
	}
	defer workerStore.Close()
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: "demo", ConversationID: thread.ID,
		Directory: checkout, Owner: actor, ThreadGeneration: thread.Generation}
	if err := workerStore.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	writeMCPTestSettings(t, config.Client{GatewayEndpoint: host.URL, WorkerJournal: journal})
	getenv := func(name string) string {
		if name == "GATEWAY_API_KEY" {
			return "reassign-e2e-key"
		}
		return ""
	}

	// A session with no matching live target must be rejected before task
	// ownership or routing changes.
	args := []string{"--server", host.URL, "--project", "demo", "--session", actor.SessionID,
		"--instance", actor.InstanceID, "--provider", actor.Provider, "--os", actor.OS,
		"reassign", task.ID, "--to-agent", uuid.NewString()}
	previousDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(taskCheckout); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previousDirectory) })
	var stdout, stderr bytes.Buffer
	if err := runTasks(ctx, args, &stdout, &stderr, getenv); err == nil {
		t.Fatal("reassignment to an unregistered recipient unexpectedly succeeded")
	}
	unchanged, err := store.Task(ctx, "demo", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.Task.Status != task.Status || unchanged.Task.OwnerOrigin == nil || *unchanged.Task.OwnerOrigin != actor || !bytes.Equal(unchanged.Task.Routing, task.Routing) {
		t.Fatalf("failed reassignment mutated task: %+v", unchanged.Task)
	}

	args[len(args)-1] = recipient.SessionID
	stdout.Reset()
	stderr.Reset()
	if err := runTasks(ctx, args, &stdout, &stderr, getenv); err != nil {
		t.Fatalf("reassignment CLI: %v\n%s", err, stderr.String())
	}
	preview := filepath.Join(base, "handoff-preview.json")
	if err := os.WriteFile(preview, stdout.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	confirmArgs := append(args[:len(args)-2], "--confirm", preview)
	stdout.Reset()
	stderr.Reset()
	if err := runTasks(ctx, confirmArgs, &stdout, &stderr, getenv); err != nil {
		t.Fatalf("confirm reassignment CLI: %v\n%s", err, stderr.String())
	}
	var accepted worker.HandoffAcceptance
	if err := json.Unmarshal(stdout.Bytes(), &accepted); err != nil || accepted.Status != "accepted_pending" || accepted.TaskID != task.ID {
		t.Fatalf("CLI did not stage the handoff: %s, %v", stdout.String(), err)
	}
	beforeTransfer, err := client.Task(ctx, "demo", task.ID)
	if err != nil || beforeTransfer.OwnerOrigin == nil || *beforeTransfer.OwnerOrigin != actor || beforeTransfer.Handoff != nil {
		t.Fatalf("CLI transferred the task before worker settlement: %+v, %v", beforeTransfer, err)
	}
	// Recover the saved intent before resuming a provider or rotating the sender.
	if err := worker.Run(ctx, worker.Config{Client: client, Store: workerStore, RunID: run.ID,
		Open: func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error) {
			return nil, fmt.Errorf("provider started before staged handoff settled")
		}}); err != nil {
		t.Fatalf("settle staged CLI handoff: %v", err)
	}
	receipt, err := client.Task(ctx, "demo", task.ID)
	if err != nil || receipt.Handoff == nil || receipt.Handoff.OperationID != accepted.OperationID {
		t.Fatalf("worker did not publish the staged operation: %+v, %v", receipt, err)
	}
	if receipt.ID != task.ID || receipt.ProjectIdent != "demo" || receipt.Status != "todo" || receipt.OwnerOrigin == nil || *receipt.OwnerOrigin != recipient {
		t.Fatalf("reassignment receipt did not confirm recipient ownership: %+v", receipt)
	}
	var route struct {
		Mode   string                           `json:"mode"`
		Target storage.RegisteredTargetIdentity `json:"target"`
	}
	if err := json.Unmarshal(receipt.Routing, &route); err != nil || route.Mode != "session" || route.Target != registered.Target {
		t.Fatalf("receipt routing=%s err=%v", receipt.Routing, err)
	}
	stdout.Reset()
	if err := runTasks(ctx, confirmArgs, &stdout, &stderr, getenv); err != nil {
		t.Fatalf("replay completed CLI handoff: %v", err)
	}
	var replay worker.HandoffAcceptance
	if err := json.Unmarshal(stdout.Bytes(), &replay); err != nil || replay.Status != "transferred" || replay.OperationID != accepted.OperationID {
		t.Fatalf("CLI did not report the same completed operation: %s, %v", stdout.String(), err)
	}

	// Use the gateway client for the recipient's authenticated HTTP claim.
	claimedJSON, err := client.TaskUpdate(ctx, "demo", task.ID, storage.TaskWorkflowUpdate{Status: "in_progress"}, &recipient, nil)
	if err != nil {
		t.Fatalf("recipient claim: %v", err)
	}
	var claimed storage.Task
	if err := json.Unmarshal(claimedJSON, &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed.ID != task.ID || claimed.Status != "in_progress" || claimed.OwnerOrigin == nil || *claimed.OwnerOrigin != recipient {
		t.Fatalf("recipient claim=%+v", claimed)
	}
	stored, err := store.Task(ctx, "demo", task.ID)
	if err != nil || stored.Task.Status != "in_progress" || stored.Task.OwnerOrigin == nil || *stored.Task.OwnerOrigin != recipient {
		t.Fatalf("stored recipient claim=%+v err=%v", stored, err)
	}
	if claimed.StartedAt == nil {
		t.Fatal("recipient claim did not set its start timestamp")
	}

	setOSArgs := []string{"--server", host.URL, "--project", "demo", "--session", recipient.SessionID,
		"--instance", recipient.InstanceID, "--provider", recipient.Provider, "--os", recipient.OS,
		"set-os", task.ID, "--os", "windows"}
	stdout.Reset()
	stderr.Reset()
	if err := runTasks(ctx, setOSArgs, &stdout, &stderr, getenv); err != nil {
		t.Fatalf("recipient set-os CLI: %v\n%s", err, stderr.String())
	}
	var retagged storage.Task
	if err := json.Unmarshal(stdout.Bytes(), &retagged); err != nil {
		t.Fatalf("decode set-os receipt %q: %v", stdout.String(), err)
	}
	if retagged.ID != task.ID || retagged.Status != "todo" || retagged.OwnerAgentID != nil || retagged.OwnerOrigin != nil || retagged.StartedAt != nil || retagged.DoneAt != nil {
		t.Fatalf("incompatible owner or timestamps remained after OS retag: %+v", retagged)
	}
	if string(retagged.Routing) != `{"mode":"auto"}` {
		t.Fatalf("session routing was not reset: %s", retagged.Routing)
	}
	if len(retagged.Labels) != 2 || retagged.Labels[0] != "keep:fixture" || retagged.Labels[1] != "os:windows" {
		t.Fatalf("OS retag changed unrelated labels: %#v", retagged.Labels)
	}
	final, err := store.Task(ctx, "demo", task.ID)
	if err != nil || final.Task.OwnerOrigin != nil || final.Task.OwnerAgentID != nil || final.Task.StartedAt != nil || final.Task.Status != "todo" {
		t.Fatalf("stored OS retag state=%+v err=%v", final, err)
	}
	t.Run("MCP discovery and scoped reassignment", func(t *testing.T) {
		task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "MCP handoff", Reporter: "fixture"}, &actor)
		if err != nil {
			t.Fatal(err)
		}
		chat, err := client.CreateConversation(ctx, "demo", task.ID, actor)
		if err != nil {
			t.Fatal(err)
		}
		branch := "amux/" + task.ID
		submissionFixtureGit(t, checkout, "checkout", "-b", branch)
		submissionFixtureGit(t, checkout, "push", "--set-upstream", "origin", branch)
		if _, err := store.BindTaskCheckout(ctx, "demo", task.ID, storage.TaskCheckoutBinding{
			Repository: remote, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true,
		}, &actor); err != nil {
			t.Fatal(err)
		}
		input := strings.Join([]string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"task_agents","arguments":{"os":"linux"}}}`,
			fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"task_reassign","arguments":{"id":%q,"recipient_session_id":%q}}}`, final.Task.ID, recipient.SessionID),
			fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"task_reassign","arguments":{"id":%q,"recipient_session_id":%q}}}`, task.ID, recipient.SessionID),
			`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"agent_identity","arguments":{}}}`, "",
		}, "\n")
		var output bytes.Buffer
		writeMCPTestSettings(t, config.Client{GatewayEndpoint: host.URL})
		err = runMCP(t, ctx, []string{"--project", "demo", "--conversation", chat.ID, "--directory", checkout, "--session", actor.SessionID, "--instance", actor.InstanceID, "--provider", actor.Provider, "--os", actor.OS},
			io.NopCloser(strings.NewReader(input)), &output, io.Discard, func(string) string { return "reassign-e2e-key" })
		if err != nil {
			t.Fatal(err)
		}
		replies := strings.Split(strings.TrimSpace(output.String()), "\n")
		if len(replies) != 5 || !strings.Contains(replies[1], recipient.SessionID) || !strings.Contains(replies[2], "bound to this conversation") || strings.Contains(replies[3], `"isError":true`) {
			t.Fatalf("unexpected MCP responses: %s", output.String())
		}
		if !strings.Contains(replies[4], actor.SessionID) || !strings.Contains(replies[4], actor.InstanceID) || !strings.Contains(replies[4], "hostname") || !strings.Contains(replies[4], "display_name") || !strings.Contains(replies[4], "arch") {
			t.Fatalf("MCP did not report current worker identity: %s", replies[4])
		}
		current, err := store.Task(ctx, "demo", task.ID)
		if err != nil || current.Task.OwnerOrigin == nil || *current.Task.OwnerOrigin != actor || !strings.Contains(replies[3], branch) {
			t.Fatalf("MCP preview changed task ownership or omitted the branch: %+v, %v, %s", current, err, replies[3])
		}
	})

}
