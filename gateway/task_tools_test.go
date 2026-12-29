package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/auth"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestAgentTaskToolsCatalogSchemas(t *testing.T) {
	tools := AgentTaskTools()
	want := []string{"task_get", "project_message_thread", "task_list", "task_create", "task_delegate", "task_update_delegation", "task_set_requester", "task_claim", "task_started", "task_comment", "task_ask", "task_ci_wait", "task_release", "task_user_review", "task_done", "complete_work", "task_confirm_mutation", "task_set_changeset"}
	if len(tools) != len(want) {
		t.Fatalf("catalog length %d", len(tools))
	}
	for i, tool := range tools {
		if tool.Name != want[i] {
			t.Fatalf("tool %d: got %s want %s", i, tool.Name, want[i])
		}
		var parsed struct {
			Properties           map[string]json.RawMessage `json:"properties"`
			Required             []string                   `json:"required"`
			AdditionalProperties *bool                      `json:"additionalProperties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &parsed); err != nil {
			t.Fatalf("%s schema: %v", tool.Name, err)
		}
		if parsed.AdditionalProperties == nil || *parsed.AdditionalProperties {
			t.Fatalf("%s permits unknown arguments", tool.Name)
		}
		for _, required := range parsed.Required {
			if _, ok := parsed.Properties[required]; !ok {
				t.Fatalf("%s requires undocumented field %s", tool.Name, required)
			}
		}
	}
	for _, tc := range []struct{ name, field string }{{"task_get", "id"}, {"project_message_thread", "id"}, {"task_claim", "id"}, {"task_started", "id"}, {"task_comment", "id"}, {"task_comment", "body"}, {"task_create", "title"}, {"task_delegate", "title"}, {"task_delegate", "target_project"}, {"task_update_delegation", "id"}, {"task_set_requester", "id"}, {"task_set_changeset", "id"}, {"task_set_changeset", "changeset"}} {
		var tool storage.TaskTool
		for _, candidate := range tools {
			if candidate.Name == tc.name {
				tool = candidate
			}
		}
		var parsed struct {
			Required []string `json:"required"`
		}
		_ = json.Unmarshal(tool.InputSchema, &parsed)
		found := false
		for _, field := range parsed.Required {
			found = found || field == tc.field
		}
		if !found {
			t.Errorf("%s.%s must be explicitly required", tc.name, tc.field)
		}
	}
	for _, tc := range []struct{ name, field string }{{"task_create", "notify_results"}, {"task_delegate", "notify_results"}} {
		for _, tool := range tools {
			if tool.Name != tc.name {
				continue
			}
			var parsed struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if err := json.Unmarshal(tool.InputSchema, &parsed); err != nil || len(parsed.Properties[tc.field]) == 0 {
				t.Errorf("%s schema omitted %s", tc.name, tc.field)
			}
		}
	}
	tools[0].InputSchema[0] = 'x'
	if AgentTaskTools()[0].InputSchema[0] != '{' {
		t.Fatal("catalog schema bytes are shared with callers")
	}
}

func TestStandaloneConversationTaskToolsCatalogSchemas(t *testing.T) {
	tools := StandaloneConversationTaskTools()
	want := []string{"task_get", "project_message_thread", "task_list", "task_create", "task_delegate", "task_comment"}
	if len(tools) != len(want) {
		t.Fatalf("local catalog length %d, want %d", len(tools), len(want))
	}
	byName := make(map[string]storage.TaskTool, len(tools))
	for i, tool := range tools {
		if tool.Name != want[i] {
			t.Fatalf("tool %d: got %s want %s", i, tool.Name, want[i])
		}
		byName[tool.Name] = tool
		var parsed struct {
			Properties           map[string]json.RawMessage `json:"properties"`
			Required             []string                   `json:"required"`
			AdditionalProperties *bool                      `json:"additionalProperties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &parsed); err != nil {
			t.Fatalf("%s schema: %v", tool.Name, err)
		}
		if parsed.AdditionalProperties == nil || *parsed.AdditionalProperties {
			t.Fatalf("%s permits unknown arguments", tool.Name)
		}
		for _, required := range parsed.Required {
			if _, ok := parsed.Properties[required]; !ok {
				t.Fatalf("%s requires undocumented field %s", tool.Name, required)
			}
		}
	}
	for _, name := range []string{"task_create", "task_delegate"} {
		var parsed struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(byName[name].InputSchema, &parsed); err != nil {
			t.Fatalf("%s schema: %v", name, err)
		}
		if _, hasNotify := parsed.Properties["notify_results"]; hasNotify {
			t.Errorf("%s local schema must omit notify_results", name)
		}
		if name == "task_delegate" {
			if strings.Contains(strings.ToLower(byName[name].Description), "defaults to") {
				t.Errorf("task_delegate local description still claims default parent: %q", byName[name].Description)
			}
			if strings.Contains(strings.ToLower(parsed.Properties["parent"].Description), "defaults to") {
				t.Errorf("task_delegate local parent description still claims default parent: %q", parsed.Properties["parent"].Description)
			}
			hasParent := false
			for _, field := range parsed.Required {
				hasParent = hasParent || field == "parent"
			}
			if !hasParent {
				t.Errorf("task_delegate local schema must require parent: %v", parsed.Required)
			}
		}
	}
	if _, err := ParseTaskCreateArgs(json.RawMessage(`{"title":"x","root_reason":"user-directed","specification":"spec","notify_results":true}`), false); err == nil || !strings.Contains(err.Error(), `unknown argument "notify_results"`) {
		t.Fatalf("ParseTaskCreateArgs local mode accepted notify_results: %v", err)
	}
	if _, err := ParseTaskDelegateArgs(json.RawMessage(`{"title":"x","target_project":"other"}`), true, false); err == nil || !strings.Contains(err.Error(), "parent is required") {
		t.Fatalf("ParseTaskDelegateArgs local mode accepted omitted parent: %v", err)
	}
	if _, err := ParseTaskDelegateArgs(json.RawMessage(`{"title":"x","target_project":"other","parent":"p1","notify_results":true}`), true, false); err == nil || !strings.Contains(err.Error(), `unknown argument "notify_results"`) {
		t.Fatalf("ParseTaskDelegateArgs local mode accepted notify_results: %v", err)
	}
	tools[0].InputSchema[0] = 'x'
	if StandaloneConversationTaskTools()[0].InputSchema[0] != '{' {
		t.Fatal("local catalog schema bytes are shared with callers")
	}
}

func invokeTaskTool(t *testing.T, a *Gateway, actor *agent.Origin, conversationID, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.SetPathValue("ident", "tasks")
	r.SetPathValue("conversation", conversationID)
	r.Header.Set("X-Agent-Session-Id", actor.SessionID)
	r.Header.Set("X-Agent-Instance-Id", actor.InstanceID)
	r.Header.Set("X-Agent-Provider", actor.Provider)
	r.Header.Set("X-Agent-Os", actor.OS)
	w := httptest.NewRecorder()
	a.callTaskTool(w, r)
	return w
}

func TestTaskToolLifecycleAndStrictArguments(t *testing.T) {
	store, _ := taskAPI(t)
	ctx := context.Background()
	actor := apiActor()
	if _, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Fenced workflow", Reporter: actor.SessionID, RootReason: stringPtr("user-directed"), Details: stringPtr("Exercise workflow")}, actor); err != nil {
		t.Fatal(err)
	}
	tasks, err := store.Tasks(ctx, "tasks", []string{"todo"}, true)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks: %v %d", err, len(tasks))
	}
	conversation, err := store.CreateConversation(ctx, "tasks", tasks[0].ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(store, "unused")
	call := func(name, args string) storage.ToolResult {
		w := invokeTaskTool(t, a, actor, conversation.ID, `{"name":"`+name+`","arguments":`+args+`}`)
		if w.Code != 200 {
			t.Fatalf("%s HTTP %d: %s", name, w.Code, w.Body.String())
		}
		var result storage.ToolResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	id := tasks[0].ID
	if got := call("task_claim", `{"id":"`+id+`"}`); got.IsError {
		t.Fatalf("claim: %+v", got)
	}
	if got := call("task_started", `{"id":"`+id+`"}`); got.IsError {
		t.Fatalf("started: %+v", got)
	}
	if got := call("task_ci_wait", `{"id":"`+id+`","minutes":20}`); got.IsError || !strings.Contains(got.Content[0].Text, "CI wait recorded for 20 minutes") {
		t.Fatalf("ci wait: %+v", got)
	}
	if got := call("task_ci_wait", `{"id":"`+id+`","minutes":61}`); !got.IsError || !strings.Contains(got.Content[0].Text, "minutes must be between 0 and 60") {
		t.Fatalf("long ci wait: %+v", got)
	}
	if got := call("task_done", `{"id":"`+id+`"}`); !got.IsError || !strings.Contains(got.Content[0].Text, "Did this task mutate any files?") {
		t.Fatalf("guided question: %+v", got)
	}
	if got := call("task_confirm_mutation", `{"id":"`+id+`"}`); got.IsError || !strings.Contains(got.Content[0].Text, "task_set_changeset") || !strings.Contains(got.Content[0].Text, "id: "+id) || !strings.Contains(got.Content[0].Text, "changeset:") || strings.Contains(got.Content[0].Text, "amux set-changeset") {
		t.Fatalf("confirm: %+v", got)
	}
	if got := call("task_set_changeset", `{"id":"`+id+`","changeset":["file.go"]}`); got.IsError {
		t.Fatalf("changeset: %+v", got)
	}
	detail, err := store.Task(ctx, "tasks", id)
	if err != nil || detail.Task.Status != "done" || len(detail.Task.Changeset) != 1 {
		t.Fatalf("done task %+v: %v", detail, err)
	}
	if got := call("task_get", `{"id":"`+id+`","surprise":true}`); !got.IsError || !strings.Contains(got.Content[0].Text, "unknown argument") {
		t.Fatalf("unknown argument: %+v", got)
	}
	if got := call("task_list", `{"status":null}`); !got.IsError || !strings.Contains(got.Content[0].Text, "invalid status") {
		t.Fatalf("null status: %+v", got)
	}
	if got := call("task_set_changeset", `{"id":"`+id+`"}`); !got.IsError || !strings.Contains(got.Content[0].Text, "changeset is required") {
		t.Fatalf("missing explicit changeset: %+v", got)
	}
}

func TestTaskToolStaleConversationRejected(t *testing.T) {
	store, _ := taskAPI(t)
	ctx := context.Background()
	owner := apiActor()
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Handoff", Reporter: owner.SessionID, RootReason: stringPtr("user-directed"), Details: stringPtr("Check stale actor")}, owner)
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.CreateConversation(ctx, "tasks", task.ID, owner)
	if err != nil {
		t.Fatal(err)
	}
	current := *owner
	current.InstanceID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	if _, err := store.ResumeConversation(ctx, "tasks", c.ID, owner.InstanceID, &current); err != nil {
		t.Fatal(err)
	}
	w := invokeTaskTool(t, newAPI(store, "unused"), owner, c.ID, `{"name":"task_done","arguments":{"id":"`+task.ID+`","changeset":null}}`)
	if w.Code != 409 {
		t.Fatalf("stale caller HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestTaskToolDoneWithExplicitNullChangeset(t *testing.T) {
	store, _ := taskAPI(t)
	ctx := context.Background()
	actor := apiActor()
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "No file changes", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := store.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(store, "unused")
	for _, call := range []struct {
		name string
		args string
	}{{"task_claim", `{"id":"` + task.ID + `"}`}, {"task_done", `{"id":"` + task.ID + `","changeset":null}`}} {
		w := invokeTaskTool(t, a, actor, conversation.ID, `{"name":"`+call.name+`","arguments":`+call.args+`}`)
		var result storage.ToolResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || result.IsError {
			t.Fatalf("%s: HTTP %d, result %+v, error %v", call.name, w.Code, result, err)
		}
	}
	detail, err := store.Task(ctx, "tasks", task.ID)
	if err != nil || detail == nil || detail.Task.Status != "done" || len(detail.Task.Changeset) != 0 {
		t.Fatalf("null changeset completion: %+v, %v", detail, err)
	}
}

func TestTaskToolCompleteWork(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	other := &agent.Origin{SessionID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", InstanceID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Provider: "claude", OS: "linux"}
	tests := []struct {
		name        string
		caller      *agent.Origin
		commit      string
		wantError   bool
		wantStatus  string
		wantComment bool
	}{
		{name: "owner completes with full hash", caller: apiActor(), commit: commit, wantStatus: "done", wantComment: true},
		{name: "short hash", caller: apiActor(), commit: commit[:7], wantError: true, wantStatus: "in_progress"},
		{name: "invalid hash", caller: apiActor(), commit: strings.Repeat("z", 40), wantError: true, wantStatus: "in_progress"},
		{name: "caller does not own the task", caller: other, commit: commit, wantError: true, wantStatus: "in_progress"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, _ := taskAPI(t)
			ctx := context.Background()
			owner := apiActor()
			a := newAPI(store, "unused")
			// Each agent claims its own task; the caller always targets the owner's task by ID.
			claim := func(actor *agent.Origin, title string) (taskID, conversationID string) {
				task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: title, Reporter: "user"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				conversation, err := store.CreateConversation(ctx, "tasks", task.ID, actor)
				if err != nil {
					t.Fatal(err)
				}
				w := invokeTaskTool(t, a, actor, conversation.ID, `{"name":"task_claim","arguments":{"id":"`+task.ID+`"}}`)
				var result storage.ToolResult
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || result.IsError {
					t.Fatalf("task_claim: HTTP %d, result %+v, error %v", w.Code, result, err)
				}
				return task.ID, conversation.ID
			}
			taskID, conversationID := claim(owner, "Pushed work")
			if *tt.caller != *owner {
				_, conversationID = claim(tt.caller, "Unrelated work")
			}
			w := invokeTaskTool(t, a, tt.caller, conversationID, `{"name":"complete_work","arguments":{"id":"`+taskID+`","commit":"`+tt.commit+`"}}`)
			var result storage.ToolResult
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 {
				t.Fatalf("complete_work: HTTP %d, body %s, error %v", w.Code, w.Body.String(), err)
			}
			if result.IsError != tt.wantError {
				t.Errorf("complete_work(%q) error\n Recv: %#v\n Want %#v", tt.commit, result, tt.wantError)
			}
			detail, err := store.Task(ctx, "tasks", taskID)
			if err != nil || detail == nil {
				t.Fatalf("task detail %+v: %v", detail, err)
			}
			if detail.Task.Status != tt.wantStatus {
				t.Errorf("complete_work(%q) status\n Recv: %#v\n Want %#v", tt.commit, detail.Task.Status, tt.wantStatus)
			}
			found := false
			for _, comment := range detail.Comments {
				found = found || (comment.AuthorType == "agent" && comment.Content == "Work completed: "+tt.commit)
			}
			if found != tt.wantComment {
				t.Errorf("complete_work(%q) completion comment\n Recv: %#v\n Want %#v", tt.commit, found, tt.wantComment)
			}
		})
	}
}

func TestTaskToolRootCreationRules(t *testing.T) {
	store, _ := taskAPI(t)
	ctx := context.Background()
	actor := apiActor()
	parent, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Parent", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := store.CreateConversation(ctx, "tasks", parent.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(store, "unused")
	invoke := func(args string) storage.ToolResult {
		w := invokeTaskTool(t, a, actor, conversation.ID, `{"name":"task_create","arguments":`+args+`}`)
		var result storage.ToolResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 {
			t.Fatalf("create response HTTP %d: %s (%v)", w.Code, w.Body.String(), err)
		}
		return result
	}
	if result := invoke(`{"title":"Unexplained root"}`); !result.IsError {
		t.Fatal("unexplained root was accepted")
	}
	if result := invoke(`{"title":"Missing specification","root_reason":"principle"}`); !result.IsError {
		t.Fatal("root without specification was accepted")
	}
	if result := invoke(`{"title":"Subtask","parent":"` + parent.ID + `"}`); result.IsError {
		t.Fatalf("valid subtask rejected: %+v", result)
	}
}

func TestTaskToolCreatesTasksWithoutChangingStandaloneIdentity(t *testing.T) {
	store, _ := taskAPI(t)
	ctx := context.Background()
	actor := apiActor()
	slot := 1
	target, err := store.RegisterTarget(auth.WithEnrolledMachine(ctx, "test-host"), "tasks", storage.TargetRegistration{Slot: &slot, Origin: *actor, Generation: actor.InstanceID}, time.Now())
	if err != nil || target.Agent == nil {
		t.Fatalf("register actor: %+v %v", target, err)
	}
	chat, err := store.CreateConversation(ctx, "tasks", "", actor)
	if err != nil {
		t.Fatal(err)
	}
	api := newAPI(store, "unused")
	create := func(title string) storage.Task {
		t.Helper()
		arguments, err := json.Marshal(map[string]string{"title": title, "root_reason": "user-directed", "specification": "Requested from the conversation."})
		if err != nil {
			t.Fatal(err)
		}
		response := invokeTaskTool(t, api, actor, chat.ID, `{"name":"task_create","arguments":`+string(arguments)+`}`)
		var result storage.ToolResult
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != 200 || result.IsError || len(result.Content) != 1 {
			t.Fatalf("task creation HTTP %d: %s (%v)", response.Code, response.Body, err)
		}
		var task storage.Task
		if err := json.Unmarshal([]byte(result.Content[0].Text), &task); err != nil || task.ID == "" {
			t.Fatalf("task response %+v: %v", task, err)
		}
		return task
	}
	first := create("First conversation task")
	second := create("Further conversation task")
	linked, err := store.Conversation(ctx, "tasks", chat.ID)
	if err != nil || linked == nil || linked.TaskID != "" || linked.ID != target.Agent.ID || first.ID == second.ID {
		t.Fatalf("conversation link %+v: %v", linked, err)
	}
	items, err := store.TaskConversations(ctx, "tasks", first.ID, "", 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("linked task history %+v: %v", items, err)
	}
}

func stringPtr(value string) *string { return &value }

func TestTaskAskToolRaisesQuestionListedUntilUserAnswers(t *testing.T) {
	store, _ := taskAPI(t)
	ctx := context.Background()
	actor := apiActor()
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Blocked work", Reporter: actor.SessionID, RootReason: stringPtr("user-directed"), Details: stringPtr("Exercise questions")}, actor)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := store.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(store, "unused")
	call := func(name, args string) storage.ToolResult {
		w := invokeTaskTool(t, a, actor, conversation.ID, `{"name":"`+name+`","arguments":`+args+`}`)
		var result storage.ToolResult
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("%s HTTP %d: %s", name, w.Code, w.Body.String())
		}
		return result
	}
	if got := call("task_claim", `{"id":"`+task.ID+`"}`); got.IsError {
		t.Fatalf("claim: %+v", got)
	}
	if got := call("task_ask", `{"id":"`+task.ID+`","question":""}`); !got.IsError || !strings.Contains(got.Content[0].Text, "question must be non-empty") {
		t.Fatalf("blank question: %+v", got)
	}
	if got := call("task_ask", `{"id":"`+task.ID+`","question":"Keep or drop?","options":["Keep","Drop"]}`); got.IsError {
		t.Fatalf("ask: %+v", got)
	}
	list := func() []storage.TaskQuestion {
		w := httptest.NewRecorder()
		a.openTaskQuestions(w, httptest.NewRequest("GET", "/v1/questions", nil))
		var questions []storage.TaskQuestion
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &questions) != nil {
			t.Fatalf("questions HTTP %d: %s", w.Code, w.Body.String())
		}
		return questions
	}
	if questions := list(); len(questions) != 1 || questions[0].TaskID != task.ID || len(questions[0].Options) != 2 {
		t.Fatalf("listed questions: %+v", questions)
	}
	mux := http.NewServeMux()
	a.registerTaskRoutes(mux)
	answer := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/v1/projects/tasks/tasks/"+task.ID+"/comments", strings.NewReader(body)))
		return w
	}
	questionID := list()[0].ID
	if w := answer(`{"content":"Keep","author":"user","author_type":"agent","question_id":"` + questionID + `"}`); w.Code != 400 {
		t.Fatalf("agent answered a question: HTTP %d %s", w.Code, w.Body.String())
	}
	if w := answer(`{"content":"Keep","author":"user","author_type":"user","question_id":"` + questionID + `"}`); w.Code != 200 {
		t.Fatalf("answer HTTP %d: %s", w.Code, w.Body.String())
	}
	if w := answer(`{"content":"Again","author":"user","author_type":"user","question_id":"` + questionID + `"}`); w.Code != 409 {
		t.Fatalf("closed question answered again: HTTP %d %s", w.Code, w.Body.String())
	}
	if questions := list(); len(questions) != 0 {
		t.Fatalf("answered question still listed: %+v", questions)
	}
}

func TestGatewayClientAnswerTaskQuestionAcceptsQuotedAcknowledgement(t *testing.T) {
	store, h := taskAPI(t)
	ctx := context.Background()
	actor := apiActor()
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Blocked work", Reporter: actor.SessionID, RootReason: stringPtr("user-directed"), Details: stringPtr("Exercise answers")}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyTaskTransition(ctx, "tasks", task.ID, "in_progress", actor, storage.TaskTransitionPolicy{}); err != nil {
		t.Fatal(err)
	}
	question, err := store.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?\nPick one.", []string{"main"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	client, err := gatewayclient.New(srv.URL, "task-key", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	comment, err := client.AnswerTaskQuestion(ctx, "tasks", task.ID, question.ID, question.Question, "main")
	if err != nil {
		t.Fatalf("answer rejected: %v", err)
	}
	if comment.Content != storage.TaskAnswerComment(question.Question, "main") {
		t.Fatalf("answer comment = %q", comment.Content)
	}
	if detail, err := store.Task(ctx, "tasks", task.ID); err != nil || detail.Task.WaitingOnUser {
		t.Fatalf("answered task still waiting: %+v, %v", detail, err)
	}
}

func TestProjectMessageThreadTaskToolIsScopedReadOnlyAndReturnsFullText(t *testing.T) {
	ctx := context.Background()
	store, _ := taskAPI(t)
	actor := apiActor()
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Thread reader", Reporter: actor.SessionID, RootReason: stringPtr("user-directed"), Details: stringPtr("Read a project message")}, actor)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := store.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	content := strings.Repeat("original-full-message-", 4000) + "tail-marker-after-inbox-ack"
	message, err := store.CreateHumanProjectMessage(ctx, "tasks", storage.HumanProjectMessageInput{Content: content})
	if err != nil {
		t.Fatal(err)
	}
	if confirmed, err := store.ConfirmProjectMessage(ctx, "tasks", actor.SessionID, message.ID); err != nil || !confirmed {
		t.Fatalf("inbox confirmation=%t err=%v", confirmed, err)
	}
	if err := store.InsertProject(ctx, storage.Project{Ident: "other", ChannelName: "none", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	foreign, err := store.CreateHumanProjectMessage(ctx, "other", storage.HumanProjectMessageInput{Content: "foreign project thread"})
	if err != nil {
		t.Fatal(err)
	}
	threadBefore, err := store.GetProjectMessageThread(ctx, "tasks", message.ID)
	if err != nil {
		t.Fatal(err)
	}

	invoke := func(origin *agent.Origin, args string) storage.ToolResult {
		t.Helper()
		w := invokeTaskTool(t, newAPI(store, "unused"), origin, conversation.ID, `{"name":"project_message_thread","arguments":`+args+`}`)
		if w.Code != 200 {
			t.Fatalf("tool HTTP %d: %s", w.Code, w.Body.String())
		}
		var result storage.ToolResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := invoke(actor, fmt.Sprintf(`{"id":%d}`, message.ID))
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("thread result=%+v", result)
	}
	var thread storage.ProjectMessageThread
	if err := json.Unmarshal([]byte(result.Content[0].Text), &thread); err != nil {
		t.Fatal(err)
	}
	if thread.Root.ID != message.ID || thread.Root.Content != content || !strings.HasSuffix(thread.Root.Content, "tail-marker-after-inbox-ack") || thread.State != "acknowledged" || len(thread.Confirmations) != 1 || thread.Confirmations[0].AgentID != actor.SessionID {
		t.Fatalf("thread tool returned truncated or inconsistent original: rootbytes=%d state=%q confirmations=%+v", len(thread.Root.Content), thread.State, thread.Confirmations)
	}
	if bad := invoke(actor, fmt.Sprintf(`{"id":%d,"project":"other"}`, message.ID)); !bad.IsError || !strings.Contains(bad.Content[0].Text, "unknown argument") {
		t.Fatalf("caller-controlled project was accepted: %+v", bad)
	}
	if bad := invoke(actor, fmt.Sprintf(`{"id":%d}`, foreign.ID)); !bad.IsError || !strings.Contains(bad.Content[0].Text, "not found in this project") {
		t.Fatalf("foreign message was exposed: %+v", bad)
	}
	if bad := invoke(actor, `{"id":0}`); !bad.IsError {
		t.Fatalf("non-positive message ID was accepted: %+v", bad)
	}
	stale := *actor
	stale.InstanceID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	w := invokeTaskTool(t, newAPI(store, "unused"), &stale, conversation.ID, `{"name":"project_message_thread","arguments":{"id":1}}`)
	if w.Code == 200 {
		t.Fatalf("stale conversation owner was accepted: %s", w.Body.String())
	}
	threadAfter, err := store.GetProjectMessageThread(ctx, "tasks", message.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(threadBefore, threadAfter) {
		t.Fatalf("read tool mutated thread/confirmations: before=%+v after=%+v", threadBefore, threadAfter)
	}
}

func TestNativeTaskCommentsPreserveRESTContentLimits(t *testing.T) {
	s, _ := taskAPI(t)
	ctx := context.Background()
	actor := apiActor()
	task, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Comment validation", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(s, "unused")
	for _, body := range []string{"", " \n\t", strings.Repeat("x", 65537)} {
		raw, _ := json.Marshal(map[string]any{"name": "task_comment", "arguments": map[string]any{"id": task.ID, "body": body}})
		w := invokeTaskTool(t, a, actor, c.ID, string(raw))
		var result storage.ToolResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || !result.IsError {
			t.Fatalf("invalid comment accepted: status=%d error=%v", w.Code, err)
		}
	}
	loaded, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || len(loaded.Comments) != 0 {
		t.Fatalf("invalid comments persisted: %+v %v", loaded, err)
	}
}

func TestRegisteredTaskAgentCanOnlyClaimItsOwnTask(t *testing.T) {
	store, _ := taskAPI(t)
	ctx := t.Context()
	actor := apiActor()
	slot := 1
	if _, err := store.RegisterTarget(auth.WithEnrolledMachine(ctx, actor.SessionID), "tasks", storage.TargetRegistration{
		Origin: *actor, Generation: actor.InstanceID, Slot: &slot,
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	first, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Current task", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := store.CreateConversation(ctx, "tasks", first.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Queued task", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(store, "unused")
	for _, tt := range []struct {
		name      string
		id        string
		wantError bool
	}{
		{name: "other task", id: second.ID, wantError: true},
		{name: "resume own task", id: first.ID},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := invokeTaskTool(t, a, actor, conversation.ID, `{"name":"task_claim","arguments":{"id":"`+tt.id+`"}}`)
			result := decodeGoalToolResult(t, response)
			if result.IsError != tt.wantError || tt.wantError && !strings.Contains(result.Content[0].Text, "bound to another task") {
				t.Fatalf("claim result: %+v", result)
			}
		})
	}
	if current, err := store.Task(ctx, "tasks", second.ID); err != nil || current.Task.Status != "todo" || current.Task.OwnerOrigin != nil {
		t.Fatalf("queued task changed: %+v %v", current, err)
	}
}

func TestNativeTaskClaimCannotBypassUnboundGoal(t *testing.T) {
	s, _ := taskAPI(t)
	ctx := context.Background()
	goal := "selected-goal-required"
	task, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Goal work", Reporter: "user", Goal: &goal}, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := apiActor()
	anchor, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Unscoped conversation anchor", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateConversationWithGoal(ctx, "tasks", anchor.ID, actor, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(s, "unused")
	w := invokeTaskTool(t, a, actor, c.ID, `{"name":"task_claim","arguments":{"id":"`+task.ID+`"}}`)
	var result storage.ToolResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || !result.IsError {
		t.Fatalf("goal claim bypass: HTTP%d result=%+v err=%v", w.Code, result, err)
	}
	loaded, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || loaded.Task.Status != "todo" || loaded.Task.OwnerOrigin != nil {
		t.Fatalf("goal task claimed: %+v %v", loaded, err)
	}
}

func invokeTaskToolAtGoal(t *testing.T, a *Gateway, actor *agent.Origin, conversationID, goal, body string, includeGoal bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.SetPathValue("ident", "tasks")
	r.SetPathValue("conversation", conversationID)
	r.Header.Set("X-Agent-Session-Id", actor.SessionID)
	r.Header.Set("X-Agent-Instance-Id", actor.InstanceID)
	r.Header.Set("X-Agent-Provider", actor.Provider)
	r.Header.Set("X-Agent-Os", actor.OS)
	if includeGoal {
		r.Header.Set("X-Task-Goal", goal)
	}
	w := httptest.NewRecorder()
	a.callTaskTool(w, r)
	return w
}

func decodeGoalToolResult(t *testing.T, response *httptest.ResponseRecorder) storage.ToolResult {
	t.Helper()
	var result storage.ToolResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != 200 {
		t.Fatalf("task tool HTTP%d: %s (%v)", response.Code, response.Body.String(), err)
	}
	return result
}

func TestTaskToolsCarrySelectedGoalThroughListCreateAndClaim(t *testing.T) {
	ctx := context.Background()
	store, _ := taskAPI(t)
	actor := apiActor()
	goal := "Release"
	otherGoal := "Other"
	parent, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Conversation scope", Reporter: actor.SessionID}, actor)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := store.CreateConversation(ctx, "tasks", parent.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	releaseTask, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Release queue", Reporter: "user", Goal: &goal}, nil)
	if err != nil {
		t.Fatal(err)
	}
	otherTask, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Other queue", Reporter: "user", Goal: &otherGoal}, nil)
	if err != nil {
		t.Fatal(err)
	}
	unscopedTask, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Unscoped queue", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(store, "unused")
	list := invokeTaskToolAtGoal(t, a, actor, conversation.ID, "  Release  ", `{"name":"task_list","arguments":{}}`, true)
	result := decodeGoalToolResult(t, list)
	if result.IsError {
		t.Fatalf("selected list: %+v", result)
	}
	var listed []storage.TaskSummary
	if err := json.Unmarshal([]byte(result.Content[0].Text), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != releaseTask.ID {
		t.Fatalf("selected queue returned %+v; want only %s", listed, releaseTask.ID)
	}
	unscoped := invokeTaskToolAtGoal(t, a, actor, conversation.ID, "", `{"name":"task_list","arguments":{}}`, true)
	result = decodeGoalToolResult(t, unscoped)
	if result.IsError {
		t.Fatalf("unscoped list: %+v", result)
	}
	listed = nil
	if err := json.Unmarshal([]byte(result.Content[0].Text), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 || listed[0].ID != parent.ID && listed[1].ID != parent.ID || listed[0].ID != unscopedTask.ID && listed[1].ID != unscopedTask.ID {
		t.Fatalf("explicit unscoped queue returned %+v", listed)
	}
	missingHeader := invokeTaskToolAtGoal(t, a, actor, conversation.ID, "", `{"name":"task_list","arguments":{}}`, false)
	result = decodeGoalToolResult(t, missingHeader)
	if result.IsError {
		t.Fatalf("missing-header list: %+v", result)
	}
	listed = nil
	if err := json.Unmarshal([]byte(result.Content[0].Text), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 {
		t.Fatalf("missing X-Task-Goal exposed non-default queues: %+v", listed)
	}

	created := invokeTaskToolAtGoal(t, a, actor, conversation.ID, goal, `{"name":"task_create","arguments":{"title":"Inherited goal","parent":"`+parent.ID+`"}}`, true)
	result = decodeGoalToolResult(t, created)
	if result.IsError {
		t.Fatalf("selected task create: %+v", result)
	}
	var createdTask storage.Task
	if err := json.Unmarshal([]byte(result.Content[0].Text), &createdTask); err != nil || createdTask.Goal == nil || *createdTask.Goal != goal {
		t.Fatalf("created task did not inherit selected goal: %+v err=%v", createdTask, err)
	}
	unscopedCreate := invokeTaskToolAtGoal(t, a, actor, conversation.ID, "", `{"name":"task_create","arguments":{"title":"Inherited unscoped goal","parent":"`+parent.ID+`"}}`, false)
	result = decodeGoalToolResult(t, unscopedCreate)
	if result.IsError {
		t.Fatalf("missing-header task create: %+v", result)
	}
	createdTask = storage.Task{}
	if err := json.Unmarshal([]byte(result.Content[0].Text), &createdTask); err != nil || createdTask.Goal != nil {
		t.Fatalf("missing header did not inherit unscoped goal: %+v err=%v", createdTask, err)
	}

	wrongClaim := invokeTaskToolAtGoal(t, a, actor, conversation.ID, otherGoal, `{"name":"task_claim","arguments":{"id":"`+releaseTask.ID+`"}}`, true)
	if result := decodeGoalToolResult(t, wrongClaim); !result.IsError {
		t.Fatalf("wrong selected goal claimed task: %+v", result)
	}
	missingClaim := invokeTaskToolAtGoal(t, a, actor, conversation.ID, "", `{"name":"task_claim","arguments":{"id":"`+releaseTask.ID+`"}}`, false)
	if result := decodeGoalToolResult(t, missingClaim); !result.IsError {
		t.Fatalf("missing selected goal claimed task: %+v", result)
	}
	correctClaim := invokeTaskToolAtGoal(t, a, actor, conversation.ID, goal, `{"name":"task_claim","arguments":{"id":"`+releaseTask.ID+`"}}`, true)
	if result := decodeGoalToolResult(t, correctClaim); result.IsError {
		t.Fatalf("matching selected goal did not claim task: %+v", result)
	}
	unscopedClaim := invokeTaskToolAtGoal(t, a, actor, conversation.ID, "", `{"name":"task_claim","arguments":{"id":"`+unscopedTask.ID+`"}}`, false)
	if result := decodeGoalToolResult(t, unscopedClaim); result.IsError {
		t.Fatalf("missing header did not select unscoped claim queue: %+v", result)
	}
	if current, err := store.Task(ctx, "tasks", otherTask.ID); err != nil || current.Task.Status != "todo" {
		t.Fatalf("other goal task changed: %+v %v", current, err)
	}
}

func TestSelectedTaskToolGoalNormalizesAndRejectsAmbiguity(t *testing.T) {
	tests := []struct {
		name    string
		values  []string
		want    string
		wantErr bool
	}{
		{name: "normalized", values: []string{"  Ship  "}, want: "Ship"},
		{name: "explicit unscoped", values: []string{""}},
		{name: "missing"},
		{name: "ambiguous", values: []string{"Ship", "Other"}, wantErr: true},
		{name: "too long", values: []string{strings.Repeat("x", 129)}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			header := make(http.Header)
			for _, value := range tt.values {
				header.Add("X-Task-Goal", value)
			}
			got, err := selectedTaskGoal(header)
			if (err != nil) != tt.wantErr {
				t.Fatalf("selectedTaskGoal error\n Recv: %v\n Want error: %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				if got == nil {
					t.Fatal("selectedTaskGoal returned a nil goal")
				}
				if *got != tt.want {
					t.Errorf("selectedTaskGoal\n Recv: %q\n Want: %q", *got, tt.want)
				}
			}
		})
	}
}

func TestTaskCommentToolReopenReturnsADoneTaskToWork(t *testing.T) {
	tests := []struct {
		name string
		// status is the state of the commented task before the call.
		status     string
		owned      bool
		arguments  map[string]any
		wantError  bool
		wantStatus string
	}{
		{name: "reopen sends a done task back to the queue", status: "done", owned: true, arguments: map[string]any{"body": "The test fails; fix the nil check.", "reopen": true}, wantStatus: "todo"},
		{name: "comment without reopen leaves a done task done", status: "done", owned: true, arguments: map[string]any{"body": "No findings."}, wantStatus: "done"},
		{name: "reopen false leaves a done task done", status: "done", owned: true, arguments: map[string]any{"body": "No findings.", "reopen": false}, wantStatus: "done"},
		{name: "reopen on an open task is an ordinary comment", status: "todo", arguments: map[string]any{"body": "Also cover Windows.", "reopen": true}, wantStatus: "todo"},
		{name: "reopen on a cancelled task is refused", status: "cancelled", owned: true, arguments: map[string]any{"body": "Fix it.", "reopen": true}, wantError: true, wantStatus: "cancelled"},
		{name: "reopen on a done task without an owner is refused", status: "done", arguments: map[string]any{"body": "Fix it.", "reopen": true}, wantError: true, wantStatus: "done"},
		{name: "reopen must be a boolean", status: "done", owned: true, arguments: map[string]any{"body": "Fix it.", "reopen": "yes"}, wantError: true, wantStatus: "done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := taskAPI(t)
			ctx := context.Background()
			actor := apiActor()
			// The commenter is another agent, working on a task of its own.
			anchor, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Review", Reporter: "user"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			chat, err := s.CreateConversation(ctx, "tasks", anchor.ID, actor)
			if err != nil {
				t.Fatal(err)
			}
			task, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Finished work", Reporter: "user"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			owner := agent.Origin{SessionID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", InstanceID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Provider: "claude", OS: "linux"}
			if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, storage.TaskWorkflowUpdate{Status: "in_progress"}, &owner); err != nil {
				t.Fatal(err)
			}
			switch {
			case tt.status == "done" && tt.owned:
				_, err = s.UpdateTaskWorkflow(ctx, "tasks", task.ID, storage.TaskWorkflowUpdate{Status: "done", Changeset: []byte("null")}, &owner)
			case tt.status == "done":
				if _, err = s.UpdateTaskWorkflow(ctx, "tasks", task.ID, storage.TaskWorkflowUpdate{Status: "todo", Changeset: []byte("null")}, &owner); err == nil {
					_, err = s.UpdateTaskWorkflow(ctx, "tasks", task.ID, storage.TaskWorkflowUpdate{Status: "done", Policy: storage.TaskTransitionPolicy{HumanRequest: true}}, nil)
				}
			case tt.status == "cancelled":
				_, err = s.CancelTask(ctx, "tasks", task.ID, "Not needed", []byte("null"), &owner)
			case tt.status == "todo":
				_, err = s.UpdateTaskWorkflow(ctx, "tasks", task.ID, storage.TaskWorkflowUpdate{Status: "todo", Changeset: []byte("null")}, &owner)
			}
			if err != nil {
				t.Fatalf("prepare %s task: %v", tt.status, err)
			}
			tt.arguments["id"] = task.ID
			raw, _ := json.Marshal(map[string]any{"name": "task_comment", "arguments": tt.arguments})
			w := invokeTaskTool(t, newAPI(s, "unused"), actor, chat.ID, string(raw))
			var result storage.ToolResult
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.IsError != tt.wantError {
				t.Errorf("task_comment(%v)\n Recv: %#v %s\n Want error %#v", tt.arguments, result.IsError, w.Body.String(), tt.wantError)
			}
			loaded, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || loaded.Task.Status != tt.wantStatus {
				t.Errorf("task status after task_comment(%v)\n Recv: %#v, %v\n Want %#v", tt.arguments, loaded.Task.Status, err, tt.wantStatus)
			}
		})
	}
}
