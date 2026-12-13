package amuxruntime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

func TestGatewayClientReadsStoredMessageThreadWithoutNativeIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "messages-cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "internal", RoomID: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	message, err := store.CreateHumanProjectMessage(ctx, "demo", storage.HumanProjectMessageInput{Content: "inline handoff"})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "synthetic-cli-key")
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("X-Agent-Session-Id") != "" {
			t.Error("readonly CLI attached native identity")
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "synthetic-cli-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := client.GetProjectMessageThread(ctx, "demo", message.ID)
	if err != nil || thread.Root.ID != message.ID || thread.Root.Content != "inline handoff" {
		t.Fatalf("thread=%+v err=%v", thread, err)
	}
	if requests.Load() != 1 {
		t.Fatalf("thread read made %d requests", requests.Load())
	}
}
