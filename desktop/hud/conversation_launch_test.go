package hud

import (
	"reflect"
	"strings"
	"testing"

	fynetest "fyne.io/fyne/v2/test"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

func TestBrowserOffersNewSessionOnlyForSelectedAgentConversation(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	client, err := gatewayclient.New("https://gateway.example", "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	browser, err := NewBrowser(BrowserConfig{Client: client, Project: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(browser.Close)
	host := "linux-host"
	browser.projectConversationItems = []storage.Conversation{{ID: "agent", FleetHostname: &host}, {ID: "task", TaskID: "task"}}
	for _, tt := range []struct {
		name string
		id   string
		want bool
	}{
		{name: "none"},
		{name: "task", id: "task"},
		{name: "agent", id: "agent", want: true},
		{name: "missing", id: "missing"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			browser.selection.ProjectConversation = tt.id
			browser.refreshConversationLaunchControls()
			if got := browser.newChatButton.Visible(); got != tt.want {
				t.Errorf("new session visibility for %q\n Recv: %#v\n Want: %#v", tt.id, got, tt.want)
			}
		})
	}
}

func TestProviderLaunchCommandUsesOnlySupportedOptions(t *testing.T) {
	tests := []struct {
		provider string
		prefs    ConversationLaunchPreferences
		want     []string
		wantErr  bool
	}{
		{"claude", ConversationLaunchPreferences{Model: "sonnet", Persona: "reviewer"}, []string{"claude", "--model", "sonnet", "--agent", "reviewer"}, false},
		{"codex", ConversationLaunchPreferences{Model: "gpt-5.1"}, []string{"codex", "--no-daemon", "app-server", "--listen", "stdio://", "--config", `model="gpt-5.1"`}, false},
		{"codex", ConversationLaunchPreferences{Persona: "review carefully"}, nil, true},
		{"antigravity", ConversationLaunchPreferences{}, nil, false},
		{"antigravity", ConversationLaunchPreferences{Model: "unknown"}, nil, true},
	}
	for _, test := range tests {
		got, err := providerLaunchCommand(test.provider, test.prefs)
		if (err != nil) != test.wantErr || !reflect.DeepEqual(got, test.want) {
			t.Errorf("providerLaunchCommand(%q) = %v, %v; want %v, error=%t", test.provider, got, err, test.want, test.wantErr)
		}
	}
	if _, err := providerLaunchCommand("claude", ConversationLaunchPreferences{Model: "sonnet\n--danger"}); err == nil || !strings.Contains(err.Error(), "control") {
		t.Fatalf("control character preference error = %v", err)
	}
}
