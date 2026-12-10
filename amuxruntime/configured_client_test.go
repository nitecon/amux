package amuxruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/clientcontrol"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/conversation"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	agentid "github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

func TestConfiguredBindingsMatchFirstCheckoutAndRegisterOnlyExplicitProjects(t *testing.T) {
	root := t.TempDir()
	remote := "https://github.com/nitecon/sample"
	makeConfiguredCheckout(t, root, "sample.bak", remote)
	first := makeConfiguredCheckout(t, root, "sample", remote)
	makeConfiguredCheckout(t, root, "sample_gorebuild", remote)
	newRemote := "https://github.com/nitecon/new-repo"
	newCheckout := makeConfiguredCheckout(t, root, "new-repo", newRemote)
	var registered atomic.Bool
	second := makeConfiguredCheckout(t, t.TempDir(), "second", remote)
	wrong := makeConfiguredCheckout(t, t.TempDir(), "wrong", "https://github.com/nitecon/wrong")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/projects" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["ident"] != "new-repo" || body["repo_url"] != "github.com/nitecon/new-repo" {
				http.Error(w, "unexpected registration", http.StatusBadRequest)
				return
			}
			registered.Store(true)
			return
		}
		inventory := []storage.ProjectOverview{{Project: storage.Project{Ident: "sample", CanonicalRemote: &remote}}}
		if registered.Load() {
			inventory = append(inventory, storage.ProjectOverview{Project: storage.Project{Ident: "new-repo", CanonicalRemote: &newRemote}})
		}
		_ = json.NewEncoder(w).Encode(inventory)
	}))
	defer server.Close()
	client, err := gatewayclient.New(server.URL, "test-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	settings := config.Client{ProjectsDirectory: root}
	ctx := context.Background()
	bindings, err := configuredBindings(ctx, client, settings)
	if err != nil || len(bindings) != 1 || bindings["sample"] != first {
		t.Fatalf("discovery did not select the first matching checkout only: %v, %v", bindings, err)
	}
	settings.ProjectURLs = []string{remote + ".git"}
	bindings, err = configuredBindings(ctx, client, settings)
	if err != nil || bindings["sample"] != first {
		t.Fatalf("URL did not resolve existing checkout: %v, %v", bindings, err)
	}
	settings.Projects = map[string]string{"sample": second}
	bindings, err = configuredBindings(ctx, client, settings)
	if err != nil || bindings["sample"] != second {
		t.Fatalf("moved %v, %v; expected %s", bindings, err, second)
	}
	settings.Projects["sample"] = wrong
	if _, err := configuredBindings(ctx, client, settings); err == nil {
		t.Fatal("accepted a checkout for a different repository")
	}
	settings.Projects = nil
	settings.ProjectURLs = []string{newRemote}
	bindings, err = configuredBindings(ctx, client, settings)
	if err != nil || len(bindings) != 2 || bindings["new-repo"] != newCheckout {
		t.Fatalf("explicit registration did not bind its checkout: %v, %v", bindings, err)
	}
}

func makeConfiguredCheckout(t *testing.T, root, name, remote string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	for _, args := range [][]string{{"init", "--quiet", dir}, {"-C", dir, "remote", "add", "origin", remote}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	checkout, err := projectid.ResolveCheckout(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return checkout.Directory
}

func TestConfiguredClientDrainsWorkersAfterCheckoutMoveOrExecutionExclusion(t *testing.T) {
	started := time.Now()
	home := t.TempDir()
	if os.PathSeparator == '\\' {
		t.Setenv("USERPROFILE", home)
	} else {
		t.Setenv("HOME", home)
	}
	t.Setenv("AMUX_GO_ACP_TEST", "1")
	// Allow time for multiple worker restarts and presence updates on Windows CI.
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	const project = "checkout-reload"
	profile := t.TempDir()
	remote := "https://github.com/nitecon/checkout-reload"
	canonical, err := projectid.CanonicalRemote(remote)
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, filepath.Join(profile, "application.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "repo", CanonicalRemote: &canonical}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	address, stopGateway := startServerCommand(t, "--profile", profile, "--profile-tls-name", "127.0.0.1",
		"--secure-instance-id", uuid.NewString(), "--listen", "127.0.0.1:0", "--discovery-bind", "127.0.0.1:0")
	defer stopGateway()
	var invitation bytes.Buffer
	if err := run(ctx, []string{"server", "peering-key", "--profile", profile}, &invitation, io.Discard, os.Getenv); err != nil {
		t.Fatal(err)
	}
	enroll := func() string {
		t.Helper()
		peer, err := storage.PairRemote(ctx, t.TempDir(), "https://"+address, strings.TrimSpace(invitation.String()))
		if err != nil {
			t.Fatal(err)
		}
		return peer.ProfilePath
	}
	workerProfile, operatorProfile := enroll(), enroll()
	operator, err := gatewayclient.NewEnrolledFromManifest("https://"+address, operatorProfile)
	if err != nil {
		t.Fatal(err)
	}
	projectsRoot := t.TempDir()
	first := makeConfiguredCheckout(t, projectsRoot, "a-old", remote)
	second := makeConfiguredCheckout(t, projectsRoot, "z-new", remote)
	// Test-process synchronization must not add user files to a task worktree.
	markers := t.TempDir()
	t.Setenv("AMUX_GO_ACP_MARKER_ROOT", markers)
	origin := t.TempDir()
	for _, args := range [][]string{
		{"-C", origin, "init", "--bare", "--initial-branch=main"},
		{"-C", first, "config", "url." + filepath.ToSlash(origin) + ".insteadOf", remote},
		{"-C", second, "config", "url." + filepath.ToSlash(origin) + ".insteadOf", remote},
		{"-C", first, "symbolic-ref", "HEAD", "refs/heads/main"},
		{"-C", first, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "Initial project"},
		{"-C", first, "push", "origin", "main"},
		{"-C", second, "fetch", "origin", "main"},
		{"-C", second, "checkout", "-B", "main", "origin/main"},
	} {
		if output, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("prepare checkout fixture: %v: %s", err, output)
		}
	}
	journal := filepath.Join(t.TempDir(), "workers.db")
	agent, err := json.Marshal([]string{os.Args[0], "-test.run=^TestNativeACPHelper$"})
	if err != nil {
		t.Fatal(err)
	}
	var poolIDs []string
	for _, dir := range []string{first, second} {
		var output bytes.Buffer
		args := []string{"-add-project", dir, "--state", journal, "--enrolled-profile", workerProfile, "--project", project, "--agent-command", string(agent)}
		if err := run(ctx, args, &output, io.Discard, os.Getenv); err != nil {
			t.Fatal(err)
		}
		poolIDs = append(poolIDs, strings.TrimSpace(strings.TrimPrefix(output.String(), "worker pool ")))
	}
	owners := make([]agentid.Origin, 0, len(poolIDs))
	workerStore, err := storage.Open(ctx, journal)
	if err != nil {
		t.Fatal(err)
	}
	for _, poolID := range poolIDs {
		slots, err := workerStore.WorkerPoolSlots(ctx, poolID)
		if err != nil || len(slots) != 1 {
			t.Fatalf("saved worker %s: %+v, %v", poolID, slots, err)
		}
		owners = append(owners, slots[0].Owner)
	}
	workerStore.Close()
	configPath := filepath.Join(home, ".amux", "config.yaml")
	settings := config.Client{EnrolledProfile: workerProfile, WorkerJournal: journal, Providers: []string{"antigravity"}}
	if err := config.SaveClient(configPath, settings); err != nil {
		t.Fatal(err)
	}

	clientCtx, stopClient := context.WithCancel(ctx)
	done := make(chan error, 1)
	hostLog, err := os.Create(filepath.Join(t.TempDir(), "host.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer hostLog.Close()
	go func() { done <- runHeadlessClient(clientCtx, nil, io.Discard, hostLog) }()
	defer func() {
		stopClient()
		if err := <-done; err != nil {
			t.Errorf("configured client: %v", err)
		}
	}()
	waitFor := func(message string, ready func() bool) {
		t.Helper()
		for !ready() {
			select {
			case <-ctx.Done():
				t.Fatal(message)
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	findTarget := func(owner agentid.Origin) *storage.RegisteredTarget {
		targets, err := operator.Targets(ctx, project)
		if err == nil {
			for _, registered := range targets {
				if registered.Target.Origin.SessionID == owner.SessionID {
					return &registered
				}
			}
		}
		return nil
	}
	beginTask := func(title string, owner agentid.Origin, dir string) (string, string) {
		t.Helper()
		waitFor("worker did not register for "+dir, func() bool { return findTarget(owner) != nil })
		task, err := operator.CreateTask(ctx, project, gatewayclient.TaskCreateInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		waitFor("task did not enter expected checkout "+dir, func() bool {
			_, err := os.Stat(filepath.Join(markers, task.ID, "prompts"))
			return err == nil
		})
		var thread string
		waitFor("worker did not create its conversation", func() bool {
			conversations, err := operator.TaskConversations(ctx, project, task.ID, "", 10)
			if err == nil && len(conversations) == 1 {
				thread = conversations[0].ID
			}
			return thread != ""
		})
		if thread != task.ID {
			t.Fatalf("primary conversation %s does not match %s", thread, task.ID)
		}
		return task.ID, thread
	}

	waitFor("client did not start without a project", func() bool {
		_, err := os.Stat(configPath + ".control")
		return err == nil
	})
	if findTarget(owners[0]) != nil || findTarget(owners[1]) != nil {
		t.Fatal("client registered a worker for an unconfigured project")
	}
	update, err := json.Marshal(clientcontrol.CheckoutChange{ProjectsDirectory: &projectsRoot})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clientcontrol.Request(ctx, configPath, http.MethodPatch, "/checkout", update); err != nil {
		t.Fatalf("desktop settings update: %v", err)
	}
	settings, err = config.ReadClient(configPath)
	if err != nil || settings.ProjectsDirectory != projectsRoot {
		t.Fatalf("desktop settings were not saved to YAML: %+v, %v", settings, err)
	}
	applyBindings := func(bindings map[string]string) string {
		t.Helper()
		settings.Projects = bindings
		if err := config.SaveClient(configPath, settings); err != nil {
			t.Fatal(err)
		}
		var result bytes.Buffer
		if err := requestClientReloadAt(ctx, configPath, &result); err != nil {
			t.Fatal(err)
		}
		return result.String()
	}
	if result := applyBindings(map[string]string{project: first}); !strings.Contains(result, "Applied 1 project bindings") {
		t.Fatalf("add checkout: %s", result)
	}
	attached, err := clientcontrol.PrepareCheckout(ctx, configPath, clientcontrol.CheckoutRequest{
		Project: project, Method: projectid.OpenInFolder, Destination: first,
	})
	if err != nil || attached.Identity.Directory != first {
		t.Fatalf("client checkout returned %+v, %v", attached, err)
	}
	firstTask, firstThread := beginTask("Task held at approval while checkout moves", owners[0], first)
	registered := findTarget(owners[0])
	if registered == nil || registered.Agent == nil {
		t.Fatal("running agent has no durable identity")
	}
	agentID := registered.Agent.ID
	badConfig := []byte("unknown: invalid\n")
	if err := os.WriteFile(configPath, badConfig, 0600); err != nil {
		t.Fatal(err)
	}
	if err := requestClientReloadAt(ctx, configPath, io.Discard); err == nil {
		t.Fatal("accepted an invalid configuration")
	}
	snapshot, err := clientcontrol.LoadWorkspace(ctx, configPath)
	if err != nil || snapshot.Projects[project] != first {
		t.Fatalf("rejected YAML changed the running workspace: %+v, %v", snapshot, err)
	}
	if result := applyBindings(map[string]string{project: second}); !strings.Contains(result, "draining ["+project+"/antigravity]") {
		t.Fatalf("move checkout: %s", result)
	}
	if target := findTarget(owners[1]); target != nil {
		t.Fatal("replacement registered before the active task finished")
	}
	finishTask := func(task, thread, directory string) {
		t.Helper()
		var permission string
		waitFor("draining checkout lost its active approval", func() bool {
			approvals, err := operator.ConversationApprovals(ctx, project)
			if err != nil {
				return false
			}
			for _, approval := range approvals {
				if approval.TaskID == task && approval.Event.ConversationID == thread {
					permission = approval.Event.ID
					return true
				}
			}
			return false
		})
		if err := operator.Enqueue(ctx, project, thread, uuid.NewString(), conversation.Command{Kind: "permission", PermissionEventID: permission, OptionID: "reject"}); err != nil {
			t.Fatal(err)
		}
		waitFor("task did not finish in "+directory, func() bool {
			events, err := operator.ConversationEvents(ctx, project, thread, 0, 100)
			if err != nil {
				return false
			}
			for _, event := range events {
				if event.Event.Kind == "turn_completed" {
					return true
				}
			}
			return false
		})
		if _, err := operator.TaskUpdate(ctx, project, task, storage.TaskWorkflowUpdate{Status: "done"}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	finishTask(firstTask, firstThread, first)
	secondTask, secondThread := beginTask("Next task runs in the new checkout", owners[1], second)
	setExcluded := func(excluded bool) string {
		t.Helper()
		payload, err := json.Marshal(clientcontrol.CheckoutChange{Project: project, ExcludeExecution: &excluded})
		if err != nil {
			t.Fatal(err)
		}
		result, err := clientcontrol.Request(ctx, configPath, http.MethodPatch, "/checkout", payload)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := config.ReadClient(configPath)
		if err != nil || saved.ExcludedProjects[project] != excluded || saved.Projects[project] != second {
			t.Fatalf("execution setting or checkout was not saved: %+v, %v", saved, err)
		}
		return string(result)
	}
	if result := setExcluded(true); !strings.Contains(result, "draining ["+project+"/antigravity]") {
		t.Fatalf("exclude execution: %s", result)
	}
	finishTask(secondTask, secondThread, second)
	snapshot, err = clientcontrol.LoadWorkspace(ctx, configPath)
	if err != nil || !snapshot.ExcludedProjects[project] || snapshot.Projects[project] != second || len(snapshot.LocalCheckouts) != 2 {
		t.Fatalf("excluded checkout was not preserved in the workspace: %+v, %v", snapshot, err)
	}
	waitFor("excluded worker still advertised itself for assignments", func() bool {
		workers, err := operator.Presence(ctx, project)
		if err != nil {
			return false
		}
		for _, worker := range workers {
			if worker.State != "gone" {
				return false
			}
		}
		return true
	})
	setExcluded(false)
	resumedTask, resumedThread := beginTask("Task runs again after allowing execution", owners[1], second)
	finishTask(resumedTask, resumedThread, second)
	settings.ProjectsDirectory = ""
	if result := applyBindings(nil); !strings.Contains(result, "Applied 0 project bindings") {
		t.Fatalf("remove checkout: %s", result)
	}
	snapshot, err = clientcontrol.LoadWorkspace(ctx, configPath)
	if err != nil || len(snapshot.Projects) != 0 || len(snapshot.LocalCheckouts) != 0 {
		t.Fatalf("removed binding was not kept separate from discovered checkouts: %+v, %v", snapshot, err)
	}
	applyBindings(map[string]string{project: first})
	var chat *storage.FleetConversation
	waitFor("operator could not open an enrolled fleet chat", func() bool {
		opened, err := operator.OpenFleetConversation(ctx, project, agentID)
		if err == nil {
			chat = opened
		}
		return chat != nil
	})
	runFleetTurn := func(prompt string, cursor gatewayclient.Cursor) gatewayclient.Cursor {
		t.Helper()
		turnStarted := time.Now()
		deadline, _ := ctx.Deadline()
		t.Logf("fleet turn %q started after %s; parent budget remaining %s", prompt, turnStarted.Sub(started), time.Until(deadline))
		commandID := uuid.NewString()
		if err := operator.Enqueue(ctx, project, chat.ID, commandID, conversation.Command{Kind: "prompt", Text: prompt}); err != nil {
			t.Fatal(err)
		}
		streamCtx, stopStream := context.WithTimeout(ctx, 8*time.Second)
		defer stopStream()
		finished := errors.New("fleet turn completed")
		receivedInput, receivedOutput := false, false
		var latestCommand *storage.ConversationCommand
		err := operator.Stream(streamCtx, project, chat.ID, cursor, func(frame gatewayclient.Frame) error {
			if frame.Event == nil {
				if frame.Command != nil {
					cursor.Commands = frame.Command.Revision
					if frame.Command.ID == commandID {
						latestCommand = frame.Command
					}
				}
				if frame.Type == "ready" {
					cursor.Generation = frame.Generation
				}
				return nil
			}
			cursor.Events = frame.Event.Sequence
			switch frame.Event.Event.Kind {
			case "user_message":
				receivedInput = frame.Event.Event.Text == prompt
			case "text_delta":
				receivedOutput = frame.Event.Event.Text == "Inspecting headless task" &&
					frame.Event.Author != nil && frame.Event.Author.AgentID == agentID
			case "permission":
				return operator.Enqueue(streamCtx, project, chat.ID, uuid.NewString(), conversation.Command{
					Kind: "permission", PermissionEventID: frame.Event.ID, OptionID: "reject",
				})
			case "turn_completed":
				return finished
			}
			return nil
		})
		if !errors.Is(err, finished) || !receivedInput || !receivedOutput {
			turnElapsed, remaining := time.Since(turnStarted), time.Until(deadline)
			log, _ := os.ReadFile(hostLog.Name())
			diagnosticCtx, stopDiagnostics := context.WithTimeout(context.Background(), 5*time.Second)
			defer stopDiagnostics()
			var localState strings.Builder
			if store, openErr := storage.Open(diagnosticCtx, journal); openErr == nil {
				for _, poolID := range poolIDs {
					slots, slotsErr := store.WorkerPoolSlots(diagnosticCtx, poolID)
					fmt.Fprintf(&localState, "pool %s slots %+v (%v)\n", poolID, slots, slotsErr)
					for _, slot := range slots {
						if slot.RunID != "" {
							run, runErr := store.WorkerRun(diagnosticCtx, slot.RunID)
							commands, commandsErr := store.WorkerCommands(diagnosticCtx, slot.RunID)
							fmt.Fprintf(&localState, "run %+v (%v), local commands %+v (%v)\n", run, runErr, commands, commandsErr)
						}
					}
				}
				store.Close()
			} else {
				fmt.Fprintf(&localState, "open journal: %v", openErr)
			}
			thread, lookupErr := operator.Conversation(diagnosticCtx, project, chat.ID)
			t.Fatalf("fleet turn %q got input %v, output %v, err %v, cursor %+v, latest command %+v, thread %+v (%v), elapsed %s, parent budget remaining %s\nlocal state:\n%s\nhost log:\n%s",
				prompt, receivedInput, receivedOutput, err, cursor, latestCommand, thread, lookupErr, turnElapsed, remaining, localState.String(), log)
		}
		return cursor
	}
	cursor := runFleetTurn("Read the fixture checkout", gatewayclient.Cursor{})
	cursor = runFleetTurn("Continue after reconnect", cursor)
	if _, err := os.Stat(filepath.Join(markers, filepath.Base(first), "prompts")); err != nil {
		t.Fatalf("fleet conversation did not run on the host checkout %q: %v", first, err)
	}
	reopened, err := operator.OpenFleetConversation(ctx, project, agentID)
	if err != nil || reopened.ID != chat.ID || reopened.Watermark == 0 || reopened.Generation != chat.Generation {
		t.Fatalf("default fleet conversation changed: %+v, %v", reopened, err)
	}
	host, err := gatewayclient.NewEnrolledFromManifest("https://"+address, workerProfile)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.ResetFleetConversation(ctx, project, chat.ID, cursor.Generation); err != nil {
		t.Fatal(err)
	}
	reset, err := operator.OpenFleetConversation(ctx, project, agentID)
	if err != nil || reset.ID != chat.ID || reset.Generation != cursor.Generation+1 ||
		reset.Owner.InstanceID == reopened.Owner.InstanceID || reset.Owner.SessionID != reopened.Owner.SessionID {
		t.Fatalf("reset did not rotate execution and generation: %+v, %v", reset, err)
	}
	wantHTTP := func(err error, status int) {
		t.Helper()
		var response *gatewayclient.HTTPError
		if !errors.As(err, &response) || response.Status != status {
			t.Fatalf("expected HTTP %d, got %v", status, err)
		}
	}
	_, err = operator.ConversationEventsAt(ctx, project, chat.ID, cursor.Generation, cursor.Events, 20)
	wantHTTP(err, http.StatusConflict)
	startupEvents, err := operator.ConversationEventsAt(ctx, project, chat.ID, reset.Generation, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range startupEvents {
		if event.Event.Kind == "user_message" || event.Event.Kind == "text_delta" {
			t.Fatalf("reset retained previous conversation output: %+v", event)
		}
	}
	runFleetTurn("Run in the new generation", gatewayclient.Cursor{Generation: reset.Generation})
	active, err := operator.Conversation(ctx, project, chat.ID)
	if err != nil || active.NativeSessionID == "" || active.Generation != reset.Generation || active.Owner.SessionID != reset.Owner.SessionID || active.Owner.InstanceID == reopened.Owner.InstanceID {
		t.Fatalf("rotated worker did not establish its native session: %+v, %v", active, err)
	}
	event := conversation.Event{Kind: "text_delta", SessionID: active.NativeSessionID, Text: "stale output"}
	_, err = host.AppendConversation(ctx, project, chat.ID, reopened.Owner, conversation.Append{ID: uuid.NewString(), Generation: active.Generation, Event: event})
	wantHTTP(err, http.StatusConflict)
	_, err = host.AppendConversation(ctx, project, chat.ID, active.Owner, conversation.Append{ID: uuid.NewString(), Generation: cursor.Generation, Event: event})
	wantHTTP(err, http.StatusConflict)
	slot := findTarget(active.Owner)
	if slot == nil || slot.Target.Origin.InstanceID == active.Owner.InstanceID {
		t.Fatalf("standalone provider replaced the pool's advertised slot: %+v", slot)
	}
	waitFor("idle pool slot stopped sending heartbeats after the reset", func() bool {
		current := findTarget(active.Owner)
		return current != nil && current.Target == slot.Target && current.SeenAt > slot.SeenAt
	})
	commentTask, err := operator.CreateTask(ctx, project, gatewayclient.TaskCreateInput{Title: "Comment from standalone conversation"})
	if err != nil {
		t.Fatal(err)
	}
	comment, err := json.Marshal(map[string]string{"id": commentTask.ID, "body": "comment from rotated standalone execution"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := host.CallTaskTool(ctx, project, chat.ID, active.Owner, "task_comment", comment)
	if err != nil || result.IsError {
		t.Fatalf("rotated worker could not use its fenced task tools: %+v, %v", result, err)
	}
	var receipt storage.TaskComment
	if len(result.Content) != 1 || json.Unmarshal([]byte(result.Content[0].Text), &receipt) != nil ||
		receipt.Attribution == nil || receipt.Attribution.AgentID != agentID || receipt.Attribution.Origin != active.Owner {
		t.Fatalf("standalone comment lost its durable attribution: %+v", result)
	}
	_, err = host.CallTaskTool(ctx, project, chat.ID, reopened.Owner, "task_comment", comment)
	wantHTTP(err, http.StatusConflict)
	_, err = host.TaskComment(ctx, project, commentTask.ID, "unfenced standalone execution", &active.Owner)
	wantHTTP(err, http.StatusConflict)
	if _, err := os.Stat(filepath.Join(home, ".amux", "conversations")); !os.IsNotExist(err) {
		t.Fatalf("configured client wrote local transcripts: %v", err)
	}

}
