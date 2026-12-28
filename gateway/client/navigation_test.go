package client

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	server "github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestNavigationReadsProjectsTasksDetailsAndConversationPages(t *testing.T) {
	ctx := context.Background()
	s, err := openGatewayClientFixture(ctx, filepath.Join(t.TempDir(), "navigation.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	goal, details := "separate-goal", "Task specification"
	task, err := s.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Browse goal work", Reporter: "user", Goal: &goal, Details: &details}, nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "linux"}
	if _, err := s.AddTaskComment(ctx, "demo", task.ID, "user", "user", "Inspect history", nil, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.CreateConversationWithGoal(ctx, "demo", task.ID, &owner, &goal); err != nil {
			t.Fatal(err)
		}
	}
	h, err := server.NewHandler(s, "key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(h)
	defer host.Close()
	c, err := New(host.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	projects, err := c.Projects(ctx)
	if err != nil || len(projects) != 1 || projects[0].Ident != "demo" {
		t.Fatalf("projects %+v %v", projects, err)
	}
	tasks, err := c.Tasks(ctx, "demo", []string{"in_progress"})
	if err != nil || len(tasks) != 1 || tasks[0].ID != task.ID || tasks[0].Status != "in_progress" {
		t.Fatalf("goal task missing from browser %+v %v", tasks, err)
	}
	events, err := c.TaskEvents(ctx, "demo")
	if err != nil || len(events) == 0 || events[0].ProjectIdent != "demo" {
		t.Fatalf("project task events %+v %v", events, err)
	}
	detail, err := c.TaskDetail(ctx, "demo", task.ID)
	if err != nil || detail.Task.ID != task.ID || detail.Task.Details == nil || *detail.Task.Details != details || len(detail.Comments) != 1 || detail.CommentCount != 1 {
		t.Fatalf("detail %+v %v", detail, err)
	}
	first, err := c.TaskConversations(ctx, "demo", task.ID, "", 1)
	if err != nil || len(first) != 1 || first[0].ID != task.ID {
		t.Fatalf("first conversation page %+v %v", first, err)
	}
	next, err := c.TaskConversations(ctx, "demo", task.ID, first[0].ID, 1)
	if err != nil || len(next) != 0 {
		t.Fatalf("next conversation page %+v %v", next, err)
	}
	projectPage, err := c.ProjectConversations(ctx, "demo", "", 1)
	if err != nil || len(projectPage) != 1 || projectPage[0].ID != first[0].ID || projectPage[0].TaskID != task.ID || projectPage[0].TaskTitle != task.Title {
		t.Fatalf("project conversation page %+v %v", projectPage, err)
	}
	otherPage, err := c.ProjectConversations(ctx, "other", "", 10)
	if err != nil || len(otherPage) != 0 {
		t.Fatalf("project conversation scope %+v %v", otherPage, err)
	}
	slot := 1
	registered, err := s.RegisterTarget(auth.WithEnrolledMachine(ctx, "navigation-host"), "demo", storage.TargetRegistration{Origin: owner, Generation: owner.InstanceID, Slot: &slot}, time.Now())
	if err != nil || registered.Agent == nil {
		t.Fatalf("register standalone agent: %+v %v", registered, err)
	}
	standalone, err := c.CreateConversation(ctx, "demo", "", owner)
	if err != nil || standalone == nil || standalone.ID != registered.Agent.ID || standalone.TaskID != "" || standalone.ProjectIdent != "demo" {
		t.Fatalf("standalone conversation %+v %v", standalone, err)
	}
	reopened, err := c.Conversation(ctx, "demo", standalone.ID)
	if err != nil || !reflect.DeepEqual(reopened, standalone) {
		t.Fatalf("reopened standalone conversation %+v %v", reopened, err)
	}
	all, err := c.ProjectConversations(ctx, "demo", "", 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("project conversations after standalone creation %+v %v", all, err)
	}
	bad, err := New(host.URL, "wrong-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Projects(ctx); err == nil {
		t.Fatal("unauthenticated project inventory accepted")
	}
	if _, err := bad.ProjectConversations(ctx, "demo", "", 10); err == nil {
		t.Fatal("unauthenticated conversation inventory accepted")
	}
}

func TestTaskDetailValidatesTaskScopeAndPreservesEnvelope(t *testing.T) {
	const id = "legacy-task-id"
	validEnvelope := `{"id":"` + id + `","project_ident":"demo","title":"Detail","status":"todo","specification":"fallback specification","comments":[{"id":"comment-1","task_id":"` + id + `","author":"user","author_type":"user","content":"saved comment"}],"comment_count":7}`
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(validEnvelope))
	}))
	defer host.Close()
	client, err := New(host.URL, "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	detail, err := client.TaskDetail(context.Background(), "demo", id)
	if err != nil || detail.Task.ID != id || detail.Task.Details == nil || *detail.Task.Details != "fallback specification" || len(detail.Comments) != 1 || detail.Comments[0].Content != "saved comment" || detail.CommentCount != 7 {
		t.Fatalf("task detail envelope changed: %+v %v", detail, err)
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"wrong project", `{"id":"` + id + `","project_ident":"other","status":"todo"}`},
		{"wrong id", `{"id":"another-legacy-id","project_ident":"demo","status":"todo"}`},
		{"unknown status", `{"id":"` + id + `","project_ident":"demo","status":"unknown"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer badHost.Close()
			badClient, err := New(badHost.URL, "secret", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := badClient.TaskDetail(context.Background(), "demo", id); err == nil {
				t.Fatal("accepted task detail outside requested scope or with unknown status")
			}
		})
	}
}

func TestSyncCheckoutsUsesRustCompatibleReplacementAndOverviewContract(t *testing.T) {
	origin := "https://github.com/example/project.git"
	var got struct {
		Hostname  string `json:"hostname"`
		Checkouts []struct {
			Project string  `json:"project"`
			Origin  *string `json:"origin"`
		} `json:"checkouts"`
	}
	var nilOriginEncoded bool
	requests := 0
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/v1/checkouts" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Fatalf("unexpected checkout request: %s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			var raw struct {
				Checkouts []map[string]json.RawMessage `json:"checkouts"`
			}
			if err := json.Unmarshal(body, &raw); err != nil {
				t.Fatal(err)
			}
			nilOriginEncoded = len(raw.Checkouts) == 2 && bytes.Equal(raw.Checkouts[1]["origin"], []byte("null"))
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode([]storage.CheckoutOverview{{
				Ident:           "project",
				CanonicalRemote: &origin,
				Machines:        []storage.MachineCheckout{{Hostname: "other-host", Origin: &origin}},
			}})
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	}))
	defer host.Close()
	client, err := New(host.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	items, err := client.SyncCheckouts(context.Background(), "this-host", []storage.CheckoutReportItem{{Project: "project", Origin: &origin}, {Project: "adhoc"}})
	if err != nil || requests != 2 {
		t.Fatalf("sync requests=%d err=%v", requests, err)
	}
	if got.Hostname != "this-host" || len(got.Checkouts) != 2 || got.Checkouts[0].Project != "project" || got.Checkouts[0].Origin == nil || *got.Checkouts[0].Origin != origin || !nilOriginEncoded {
		t.Fatalf("replacement report=%+v", got)
	}
	if len(items) != 1 || items[0].Ident != "project" || len(items[0].Machines) != 1 || items[0].Machines[0].Hostname != "other-host" || items[0].Machines[0].Origin == nil || *items[0].Machines[0].Origin != origin {
		t.Fatalf("checkout overview=%+v", items)
	}
}

func TestSyncCheckoutsRejectsEmptyHostnameBeforeRequest(t *testing.T) {
	client, err := New("http://localhost", "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SyncCheckouts(context.Background(), "  ", nil); err == nil {
		t.Fatal("empty hostname accepted")
	}
}

func TestSyncCheckoutsNilInputEncodesEmptyArray(t *testing.T) {
	requests := 0
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut {
			var body struct {
				Checkouts []json.RawMessage `json:"checkouts"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.Checkouts == nil || len(body.Checkouts) != 0 {
				t.Fatalf("empty checkout report encoded as %#v", body.Checkouts)
			}
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer host.Close()
	client, err := New(host.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SyncCheckouts(context.Background(), "this-host", nil); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("requests=%d, want PUT and GET", requests)
	}
}
