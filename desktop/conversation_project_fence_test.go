package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

func TestProjectConversationResponseCannotCrossProjectSelection(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	alphaStarted, releaseAlpha := make(chan struct{}), make(chan struct{})
	var release sync.Once
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/projects/alpha/conversations":
			close(alphaStarted)
			select {
			case <-releaseAlpha:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode([]storage.Conversation{{ID: "alpha-chat", ProjectIdent: "alpha"}})
		case "/v1/projects/beta/conversations":
			_ = json.NewEncoder(w).Encode([]storage.Conversation{{ID: "beta-chat", ProjectIdent: "beta"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		release.Do(func() { close(releaseAlpha) })
		host.Close()
	})
	client, err := gatewayclient.New(host.URL, "fixture-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	callbacks := make(chan func(), 2)
	browser := &Browser{
		ctx: ctx, client: client, selectedProject: "alpha",
		dispatch: func(fn func()) {
			select {
			case callbacks <- fn:
			case <-ctx.Done():
			}
		},
		projectConversationList: widget.NewList(func() int { return 0 }, func() fyne.CanvasObject { return widget.NewLabel("") }, func(widget.ListItemID, fyne.CanvasObject) {}),
	}
	t.Cleanup(func() {
		cancel()
		release.Do(func() { close(releaseAlpha) })
		browser.wg.Wait()
	})
	browser.loadProjectConversations()
	select {
	case <-alphaStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("alpha conversation request did not start")
	}
	browser.selectedProject = "beta"
	browser.loadProjectConversations()
	next := func(label string) {
		t.Helper()
		select {
		case callback := <-callbacks:
			callback()
		case <-time.After(3 * time.Second):
			t.Fatalf("%s response was not dispatched", label)
		}
	}
	next("beta")
	if browser.projectConversationsLoading || len(browser.projectConversationItems) != 1 || browser.projectConversationItems[0].ID != "beta-chat" {
		t.Fatalf("beta response = %+v loading=%v", browser.projectConversationItems, browser.projectConversationsLoading)
	}
	release.Do(func() { close(releaseAlpha) })
	next("stale alpha")
	if browser.selectedProject != "beta" || browser.projectConversationsLoading || len(browser.projectConversationItems) != 1 || browser.projectConversationItems[0].ID != "beta-chat" || browser.projectConversationItems[0].ProjectIdent != "beta" {
		t.Fatalf("stale alpha changed beta view: project=%q conversations=%+v loading=%v", browser.selectedProject, browser.projectConversationItems, browser.projectConversationsLoading)
	}
}
