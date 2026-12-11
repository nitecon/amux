package desktop

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2/container"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/chat"
	"github.com/nitecon/amux/conversation"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worksubmission"
)

func TestAlwaysAllowEditsSavesDirectoryRuleAndApprovesPendingRequest(t *testing.T) {
	fynetest.NewApp()
	gateway := newFakeGateway(t)
	client, err := gatewayclient.New(gateway.server.URL, "test-key", gateway.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	// The conversation runs in a task worktree; the rule belongs to the main
	// checkout so it also applies to the next task.
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(t.TempDir(), "task")
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base"}, {"worktree", "add", "-q", "-b", "task", worktree}} {
		if output, err := exec.Command("git", append([]string{"-C", directory}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	ui, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Dispatch: callbacks.dispatch, ToolApprovalsPath: path, ToolApprovalDirectory: worktree})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ui.Close(); ui.Wait(); callbacks.pump() })
	ui.Start(context.Background())
	permission := chat.Permission{EventID: "approval-event", Details: json.RawMessage(`{"command":"git log --oneline"}`), Options: []conversation.PermissionOption{{ID: "accept", Name: "Allow", Kind: "allow_once"}}}
	controls := ui.renderApprovalRule(permission)
	if len(controls) != 1 {
		t.Fatalf("missing Always allow: %v", controls)
	}
	fynetest.Tap(controls[0].(*widget.Button))
	waitForUI(t, callbacks, 3*time.Second, func() bool { return len(ui.renderApprovalRule(permission)) > 1 })
	controls = ui.renderApprovalRule(permission)
	form := controls[1].(*widget.Form)
	directoryEntry := form.Items[0].Widget.(*widget.Entry)
	pattern := form.Items[1].Widget.(*widget.Entry)
	if directoryEntry.Text != directory || pattern.Text != "git log --oneline" {
		t.Fatalf("incorrect initial rule: %q / %q", directoryEntry.Text, pattern.Text)
	}
	pattern.SetText("git log *")
	// Stream refreshes must preserve the user's edits.
	controls = ui.renderApprovalRule(permission)
	form = controls[1].(*widget.Form)
	if got := form.Items[1].Widget.(*widget.Entry).Text; got != "git log *" {
		t.Fatalf("draft lost: %q", got)
	}
	fynetest.Tap(findSettingsButton(container.NewVBox(controls...), "Save rule and allow"))
	waitForUI(t, callbacks, 3*time.Second, func() bool {
		gateway.mu.Lock()
		defer gateway.mu.Unlock()
		return len(gateway.commands) > 0
	})
	rules, err := worksubmission.LoadDirectoryToolApprovals(path, directory)
	if err != nil || !worksubmission.MatchToolApproval(rules, "git log --stat") {
		t.Fatalf("rule not saved: %v, %v", rules, err)
	}
	other, err := worksubmission.LoadDirectoryToolApprovals(path, t.TempDir())
	if err != nil || worksubmission.MatchToolApproval(other, "git log --stat") {
		t.Fatalf("rule escaped directory: %v, %v", other, err)
	}
	gateway.mu.Lock()
	command := gateway.commands[0].Command
	gateway.mu.Unlock()
	if command.Kind != "permission" || command.PermissionEventID != permission.EventID || command.OptionID != "accept" {
		t.Fatalf("wrong approval response: %#v", command)
	}
	// The rule the desktop just saved resolves the next matching request of a
	// worker in another task worktree of the same checkout, without a restart.
	next := filepath.Join(t.TempDir(), "next-task")
	if output, err := exec.Command("git", "-C", directory, "worktree", "add", "-q", "-b", "next-task", next).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, output)
	}
	var sink conversation.Sink
	session := &ruleSession{}
	forwarded := 0
	open := worker.OpenWithToolApprovals(func(_ context.Context, _ storage.WorkerRun, got conversation.Sink) (providers.Session, error) {
		sink = got
		return session, nil
	}, path)
	if _, err := open(context.Background(), storage.WorkerRun{Directory: next}, func(context.Context, conversation.Event) error { forwarded++; return nil }); err != nil {
		t.Fatal(err)
	}
	options := []conversation.PermissionOption{{ID: "accept", Kind: "allow_once"}, {ID: "cancel", Kind: "reject_once"}}
	for id, data := range map[string]string{
		"matching": `{"command":"/bin/bash -lc 'git log --stat'","cwd":"` + next + `"}`,
		"other":    `{"command":"/bin/bash -lc 'git push'","cwd":"` + next + `"}`,
	} {
		if err := sink(context.Background(), conversation.Event{Kind: "permission", RequestID: id, Data: json.RawMessage(data), Options: options}); err != nil {
			t.Fatal(err)
		}
	}
	if len(session.resolved) != 1 || session.resolved[0] != "matching/accept" || forwarded != 1 {
		t.Fatalf("worker resolved %q and forwarded %d", session.resolved, forwarded)
	}
}

type ruleSession struct {
	providers.Session
	resolved []string
}

func (s *ruleSession) ResolvePermission(_ context.Context, requestID, optionID string) error {
	s.resolved = append(s.resolved, requestID+"/"+optionID)
	return nil
}
