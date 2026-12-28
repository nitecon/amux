package client

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"
	server "github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestConversationEventsBeforeReadsTailThenOlderPages(t *testing.T) {
	ctx := t.Context()
	store, err := openGatewayClientFixture(ctx, filepath.Join(t.TempDir(), "tail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "tail", ChannelName: "tail", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tail", Title: "Tail", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	thread, err := store.CreateConversation(ctx, "tail", task.ID, &actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.BindThreadSession(ctx, "tail", task.ID, "native", thread.Generation, &actor, ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := store.AppendThreadEvent(ctx, "tail", task.ID, thread.Generation, uuid.NewString(), conversation.Event{Kind: "text_delta", SessionID: "native", Text: "delta"}, &actor); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := server.NewHandler(store, "tail-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := New(host.URL, "tail-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name       string
		generation int64
		before     int64
		limit      int
		want       []int64
		wantStatus int
	}{
		{name: "tail page", generation: thread.Generation, before: 6, limit: 2, want: []int64{4, 5}},
		{name: "older page", before: 4, limit: 2, want: []int64{2, 3}},
		{name: "first page", before: 2, limit: 2, want: []int64{1}},
		{name: "start of transcript", before: 1, limit: 2, want: []int64{}},
		{name: "beyond the watermark", before: 7, limit: 2, wantStatus: http.StatusConflict},
		{name: "superseded generation", generation: thread.Generation + 1, before: 6, limit: 2, wantStatus: http.StatusConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, err := client.ConversationEventsBefore(ctx, "tail", task.ID, tt.generation, tt.before, tt.limit)
			if tt.wantStatus != 0 {
				var response *HTTPError
				if !errors.As(err, &response) || response.Status != tt.wantStatus {
					t.Fatalf("ConversationEventsBefore(%d, %d) error\n Recv: %#v\n Want %#v", tt.before, tt.limit, err, tt.wantStatus)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := []int64{}
			for _, event := range page {
				got = append(got, event.Sequence)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("ConversationEventsBefore(%d, %d)\n Recv: %#v\n Want %#v", tt.before, tt.limit, got, tt.want)
			}
		})
	}
}
