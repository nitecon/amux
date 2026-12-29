package hud

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/client/control"
)

func openBrowserSettingsPage(t *testing.T, b *Browser, name string) {
	t.Helper()
	b.setMainView("Settings")
	button := findSettingsButton(b.mainViews["Settings"], name)
	if button == nil {
		t.Fatalf("missing Settings navigation button %q", name)
	}
	fynetest.Tap(button)
}

func findSettingsButton(object fyne.CanvasObject, name string) *widget.Button {
	switch object := object.(type) {
	case *widget.Button:
		if object.Text == name {
			return object
		}
	case *fyne.Container:
		for _, child := range object.Objects {
			if button := findSettingsButton(child, name); button != nil {
				return button
			}
		}
	case *container.ThemeOverride:
		return findSettingsButton(object.Content, name)
	case *container.Scroll:
		return findSettingsButton(object.Content, name)
	}
	return nil
}

func TestSettingsAutoPullDefaultAndUnmanagedToggle(t *testing.T) {
	b := newLocalBrowser(t)
	openBrowserSettingsPage(t, b, "Workspace")
	if b.autoPullCheck == nil {
		t.Fatal("missing Auto pull checkbox in Settings -> Workspace")
	}
	if !b.autoPullCheck.Checked {
		t.Errorf("autoPullCheck default Checked\n Recv: %#v\n Want %#v", b.autoPullCheck.Checked, true)
	}
	tests := []struct {
		name        string
		wantChecked bool
		wantStatus  string
	}{
		{name: "disable auto pull", wantChecked: false, wantStatus: "Auto pull disabled."},
		{name: "re-enable auto pull", wantChecked: true, wantStatus: "Auto pull enabled."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fynetest.Tap(b.autoPullCheck)
			if b.autoPullCheck.Checked != tt.wantChecked || b.prefs.AutoPullEnabled() != tt.wantChecked || b.autoPullStatus.Text != tt.wantStatus {
				t.Errorf("toggle auto pull\n Recv: checked=%v pref=%v status=%q\n Want: checked=%v pref=%v status=%q",
					b.autoPullCheck.Checked, b.prefs.AutoPullEnabled(), b.autoPullStatus.Text,
					tt.wantChecked, tt.wantChecked, tt.wantStatus)
			}
		})
	}
}

func TestSettingsAutoPullManagedClientSyncAndRevert(t *testing.T) {
	tests := []struct {
		name        string
		reply       string
		wantChecked bool
		wantStatus  string
	}{
		{name: "accepted disable persists", reply: "Applied 0 project bindings.", wantChecked: false, wantStatus: "Auto pull disabled."},
		{name: "rejected change reverts checkbox", reply: "Rejected configuration: invalid", wantChecked: true, wantStatus: "Could not update auto pull:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := startEditorBrowser(t, func(handler http.Handler) http.Handler { return handler })
			b := fixture.browser
			cfgPath := filepath.Join(t.TempDir(), "config.yaml")
			var patchCalls atomic.Int32
			var gotAutoPull atomic.Bool
			gotAutoPull.Store(true)
			stop, err := control.Serve(cfgPath, "https://gateway.test", "test", false, func(_ context.Context, change *control.CheckoutChange) (string, error) {
				patchCalls.Add(1)
				if change != nil && change.AutoPull != nil {
					gotAutoPull.Store(*change.AutoPull)
				}
				return tt.reply, nil
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			b.clientConfigPath = cfgPath
			openBrowserSettingsPage(t, b, "Workspace")
			fynetest.Tap(b.autoPullCheck)
			waitBrowser(t, fixture.callbacks, func() bool {
				return !b.autoPullCheck.Disabled() && strings.HasPrefix(b.autoPullStatus.Text, tt.wantStatus)
			})
			if b.autoPullCheck.Checked != tt.wantChecked {
				t.Errorf("autoPullCheck.Checked\n Recv: %#v\n Want %#v", b.autoPullCheck.Checked, tt.wantChecked)
			}
			if patchCalls.Load() != 1 || gotAutoPull.Load() {
				t.Errorf("PATCH /checkout\n Recv: calls=%d autoPull=%v\n Want: calls=1 autoPull=false", patchCalls.Load(), gotAutoPull.Load())
			}

			// Applying workspace from client updates the checkbox without sending a PATCH.
			off := false
			b.applyClientWorkspace(control.Workspace{AutoPull: &off})
			if b.autoPullCheck.Checked {
				t.Errorf("applyClientWorkspace did not uncheck autoPullCheck")
			}
			if patchCalls.Load() != 1 {
				t.Errorf("applyClientWorkspace triggered unexpected PATCH calls: %d", patchCalls.Load())
			}
		})
	}
}
