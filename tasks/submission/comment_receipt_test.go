package submission

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestRegisteredSubmissionCommentReceipt(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	origin := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	slot := 1
	registered, err := store.RegisterTarget(auth.WithEnrolledMachine(ctx, uuid.NewString()), "demo", storage.TargetRegistration{Origin: origin, Generation: origin.InstanceID, Slot: &slot}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Submission", Reporter: "user"}, &origin)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "secret", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.TaskComment(ctx, "demo", task.ID, "Work submitted", &origin)
	if err != nil {
		t.Fatal(err)
	}
	var commentValue storage.TaskComment
	if err := json.Unmarshal(raw, &commentValue); err != nil {
		t.Fatal(err)
	}
	comment := &commentValue
	if comment.Attribution == nil || comment.Attribution.AgentID != registered.Agent.ID || comment.Author != registered.Agent.DisplayName {
		t.Fatalf("unexpected registered attribution: %+v", comment)
	}
	check := func(t *testing.T, item *storage.TaskComment, want bool) {
		t.Helper()
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		_, err = validateSubmissionComment(raw, task.ID, "Work submitted", origin)
		if (err == nil) != want {
			t.Fatalf("valid=%t: %v; receipt=%+v", want, err, item)
		}
	}
	check(t, comment, true)
	cases := map[string]func(*storage.TaskComment){
		"wrong task":       func(c *storage.TaskComment) { c.TaskID = uuid.NewString() },
		"wrong content":    func(c *storage.TaskComment) { c.Content = "other" },
		"missing id":       func(c *storage.TaskComment) { c.ID = "" },
		"wrong origin":     func(c *storage.TaskComment) { o := *c.Origin; o.InstanceID = uuid.NewString(); c.Origin = &o },
		"spoofed author":   func(c *storage.TaskComment) { c.Author = "spoof" },
		"missing snapshot": func(c *storage.TaskComment) { c.Attribution = nil },
		"missing identity": func(c *storage.TaskComment) { a := *c.Attribution; a.AgentID = ""; c.Attribution = &a },
		"wrong snapshot origin": func(c *storage.TaskComment) {
			a := *c.Attribution
			a.Origin.InstanceID = uuid.NewString()
			c.Attribution = &a
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) { copy := *comment; mutate(&copy); check(t, &copy, false) })
	}
	detail, err := store.Task(ctx, "demo", task.ID)
	if err != nil || len(detail.Comments) != 1 {
		t.Fatalf("expected exactly one persisted comment: %+v %v", detail, err)
	}
}
