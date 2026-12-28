package hud

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2/container"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/desktop/chat"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/submission"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestApprovalNotificationIdentifiesPendingPermission(t *testing.T) {
	notice := approvalNotification("amux", "antigravity", "Run git log")
	if notice.Title != "Approval needed: Run git log" {
		t.Fatalf("notification title = %q", notice.Title)
	}
	if notice.Content == "" || !strings.Contains(notice.Content, "amux") || !strings.Contains(notice.Content, "Open Events") {
		t.Fatalf("notification content = %q", notice.Content)
	}
}

func TestApprovalCountRemainsVisibleOnEventsNavigation(t *testing.T) {
	button := widget.NewButton("Events", nil)
	b := &Browser{
		mainViewButtons: map[string]*widget.Button{"Events": button},
		approvalBanner:  container.NewVBox(),
		approvalNotices: map[approvalKey]approvalNotice{
			{project: "demo", conversation: "one", request: "a"}: {},
			{project: "demo", conversation: "two", request: "b"}: {},
		},
	}
	b.refreshApprovalNotices()
	if button.Text != "Events · 2 approvals" || button.Importance != widget.HighImportance {
		t.Fatalf("pending approvals were not prominent in navigation: %q (%v)", button.Text, button.Importance)
	}
	if !b.approvalBanner.Visible() || findSettingsButton(b.approvalBanner, "Review approvals") == nil {
		t.Fatal("multiple pending approvals did not display an actionable banner")
	}
}

func TestApprovalWatchFailureRemainsVisibleWithoutPendingRequests(t *testing.T) {
	fynetest.NewApp()
	b := &Browser{approvalBanner: container.NewVBox(), approvalWatchUnavailable: true}
	b.refreshApprovalNotices()
	if !b.approvalBanner.Visible() || len(b.approvalBanner.Objects) != 1 {
		t.Fatal("approval stream failure was hidden")
	}
	label := b.approvalBanner.Objects[0].(*widget.Label)
	if label.Importance != widget.WarningImportance || !strings.Contains(label.Text, "Reconnecting") {
		t.Fatalf("missing reconnect explanation: %q", label.Text)
	}
	b.approvalWatchUnavailable = false
	b.refreshApprovalNotices()
	if b.approvalBanner.Visible() {
		t.Fatal("recovered approval stream still shows a warning")
	}
}

func TestGatewayApprovalSurfacesInEventsBeforeOpeningChat(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	b := &Browser{
		mainViewButtons: map[string]*widget.Button{"Events": widget.NewButton("Events", nil)},
		approvalRows:    container.NewVBox(),
		approvalBanner:  container.NewVBox(),
	}
	pending := []storage.ConversationApproval{{
		Project: "demo",
		Owner:   agent.Origin{Provider: "antigravity"},
		Event: storage.ConversationEvent{
			ID: "approval", ConversationID: "conversation",
			Event: conversation.Event{Kind: "permission", Title: "Run hostname"},
		},
	}}
	b.applyServerApprovals(pending, nil)
	b.applyServerApprovals(pending, nil)
	if len(b.approvalNotices) != 1 || len(b.approvalRows.Objects) != 2 || b.mainViewButtons["Events"].Text != "Events · 1 approval" {
		t.Fatal("pending approval was not shown exactly once in Events")
	}
	if !b.approvalBanner.Visible() || findSettingsButton(b.approvalBanner, "Open conversation") == nil {
		t.Fatal("pending approval did not display an actionable banner")
	}
	b.applyServerApprovals(nil, nil)
	if len(b.approvalNotices) != 0 || len(b.approvalRows.Objects) != 0 || b.mainViewButtons["Events"].Text != "Events" {
		t.Fatal("resolved approval remained in Events")
	}
	if b.approvalBanner.Visible() || len(b.approvalBanner.Objects) != 0 {
		t.Fatal("resolved approval banner remained visible")
	}
}

func TestAlwaysAllowEditsSavesDirectoryRuleAndApprovesPendingRequest(t *testing.T) {
	fynetest.NewApp()
	gateway := newFakeGateway(t)
	client, err := gatewayclient.New(gateway.server.URL, "test-key", gateway.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	directory := t.TempDir()
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	ui, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Dispatch: callbacks.dispatch, ToolApprovalsPath: path, ToolApprovalDirectory: directory})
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
	callbacks.pump()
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
	rules, err := submission.LoadDirectoryToolApprovals(path, directory)
	if err != nil || !submission.MatchToolApproval(rules, "git log --stat") {
		t.Fatalf("rule not saved: %v, %v", rules, err)
	}
	other, err := submission.LoadDirectoryToolApprovals(path, t.TempDir())
	if err != nil || submission.MatchToolApproval(other, "git log --stat") {
		t.Fatalf("rule escaped directory: %v, %v", other, err)
	}
	gateway.mu.Lock()
	command := gateway.commands[0].Command
	gateway.mu.Unlock()
	if command.Kind != "permission" || command.PermissionEventID != permission.EventID || command.OptionID != "accept" {
		t.Fatalf("wrong approval response: %#v", command)
	}
}

func TestAlwaysAllowOnlyForConversationsOnThisHostsWorker(t *testing.T) {
	host := httptest.NewServer(http.NotFoundHandler())
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "browser-test", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { browser.Close(); browser.Wait(); callbacks.pump() })
	browser.workPreferencesPath = filepath.Join(t.TempDir(), "work-preferences.json")
	local, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	local = strings.TrimSpace(local)
	remote := "remote-" + local
	for name, test := range map[string]struct {
		hostname *string
		want     string
	}{
		"local worker":  {&local, browser.workPreferencesPath},
		"remote worker": {&remote, ""},
		"unknown host":  {nil, ""},
	} {
		chat := browser.chatForConversation(storage.Conversation{ID: name, ProjectIdent: "demo", Provider: "claude", FleetHostname: test.hostname})
		if chat == nil {
			t.Fatalf("%s: conversation did not open", name)
		}
		if chat.toolApprovalsPath != test.want {
			t.Errorf("%s: tool approvals path = %q, want %q", name, chat.toolApprovalsPath, test.want)
		}
	}
}
