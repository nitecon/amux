package client

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	server "github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestExportConversationIncludesOnlyCapturedWatermark(t *testing.T) {
	ctx := t.Context()
	store, err := openGatewayClientFixture(ctx, filepath.Join(t.TempDir(), "export.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "export", ChannelName: "export", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "export", Title: "Export", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	thread, err := store.CreateConversation(ctx, "export", task.ID, &actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.BindThreadSession(ctx, "export", task.ID, "native", thread.Generation, &actor, ""); err != nil {
		t.Fatal(err)
	}
	appendEvent := func() error {
		_, err := store.AppendThreadEvent(ctx, "export", task.ID, thread.Generation, uuid.NewString(), conversation.Event{Kind: "text_delta", SessionID: "native", Text: "two\nlines"}, &actor)
		return err
	}
	for i := 0; i < 101; i++ {
		if err := appendEvent(); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := server.NewHandler(store, "export-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") == "100" {
			if err := appendEvent(); err != nil {
				t.Errorf("concurrent append: %v", err)
				http.Error(w, "append failed", 500)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	client, err := New(host.URL, "export-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := client.ExportConversation(ctx, "export", task.ID, &output); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(&output)
	var count int64
	for lines.Scan() {
		count++
		var entry storage.ConversationEvent
		if err := json.Unmarshal(lines.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Sequence != count || entry.ConversationID != task.ID || entry.Event.Text != "two\nlines" {
			t.Fatalf("unexpected export record %d: %+v", count, entry)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	current, err := store.Conversation(ctx, "export", task.ID)
	if err != nil || current.Watermark != 102 || count != 101 {
		t.Fatalf("exported %d entries, final thread %+v: %v", count, current, err)
	}
}
