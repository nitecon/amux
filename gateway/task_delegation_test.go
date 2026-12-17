package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestTaskDelegationHTTPAndToolLifecycle(t *testing.T) {
	store, handler := taskAPI(t)
	ctx := context.Background()
	if err := store.InsertProject(ctx, storage.Project{Ident: "target", ChannelName: "none", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	actor := apiActor()
	parent, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Parent", Reporter: actor.SessionID, RootReason: stringPtr("user-directed"), Details: stringPtr("Delegation scope")}, actor)
	if err != nil {
		t.Fatal(err)
	}

	caps := taskRequest(handler, http.MethodGet, "/v1/tasks/capabilities", "", nil)
	if caps.Code != http.StatusOK || strings.TrimSpace(caps.Body.String()) != `{"changeset_confirmation":1,"guided_confirmation":1,"native_worker_assignment":1,"requester_subscriptions":1,"task_hierarchy":1}` {
		t.Fatalf("capabilities %d %s", caps.Code, caps.Body.String())
	}
	body, _ := json.Marshal(map[string]any{"target_project_ident": "target", "title": "Handoff", "parent_task_id": parent.ID, "specification": "literal $(text)"})
	created := taskRequest(handler, http.MethodPost, "/v1/projects/tasks/tasks/delegate", string(body), actor)
	if created.Code != http.StatusOK {
		t.Fatalf("delegation %d %s", created.Code, created.Body.String())
	}
	var receipt storage.TaskDelegationResult
	if err := json.Unmarshal(created.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.SourceTask.Parent == nil || receipt.SourceTask.Parent.ID != parent.ID || receipt.SourceTask.ProjectIdent != "tasks" || receipt.TargetTask.ProjectIdent != "target" || receipt.TargetTask.Parent == nil || receipt.TargetTask.Parent.ID != receipt.SourceTask.ID {
		t.Fatalf("invalid delegation receipt: %+v", receipt)
	}

	conversation, err := store.CreateConversation(ctx, "tasks", parent.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	api := newAPI(store, "unused")
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"task_delegate","arguments":{"title":"Tool handoff","target_project":"target"}}`))
	request.SetPathValue("ident", "tasks")
	request.SetPathValue("conversation", conversation.ID)
	request.Header.Set("X-Agent-Session-Id", actor.SessionID)
	request.Header.Set("X-Agent-Instance-Id", actor.InstanceID)
	request.Header.Set("X-Agent-Provider", actor.Provider)
	request.Header.Set("X-Agent-Os", actor.OS)
	response := httptest.NewRecorder()
	api.callTaskTool(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("MCP tool HTTP %d: %s", response.Code, response.Body.String())
	}
	var toolResult storage.ToolResult
	if err := json.Unmarshal(response.Body.Bytes(), &toolResult); err != nil || toolResult.IsError {
		t.Fatalf("MCP tool result %+v err=%v", toolResult, err)
	}
	var toolReceipt storage.TaskDelegationResult
	if err := json.Unmarshal([]byte(toolResult.Content[0].Text), &toolReceipt); err != nil {
		t.Fatalf("MCP delegation receipt %q: %v", toolResult.Content[0].Text, err)
	}
	if toolReceipt.SourceTask.Parent == nil || toolReceipt.SourceTask.Parent.ID != parent.ID {
		t.Fatalf("MCP did not default to conversation task: %+v", toolReceipt.SourceTask.Parent)
	}
}

func TestTaskDelegationAllowsHumanRoot(t *testing.T) {
	store, handler := taskAPI(t)
	if err := store.InsertProject(context.Background(), storage.Project{Ident: "target", ChannelName: "none", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	response := taskRequest(handler, http.MethodPost, "/v1/projects/tasks/tasks/delegate", `{"target_project_ident":"target","title":"User handoff","details":"literal details"}`, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("human root delegation %d: %s", response.Code, response.Body.String())
	}
	var receipt storage.TaskDelegationResult
	if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.SourceTask.Parent != nil || receipt.SourceTask.OwnerOrigin != nil || receipt.SourceTask.Details == nil || *receipt.SourceTask.Details != "literal details" {
		t.Fatalf("unexpected human root receipt: %+v", receipt.SourceTask)
	}
}

func delegationUpdateAPIForTest(t *testing.T) (*storage.Store, http.Handler, *agent.Origin, *storage.Task, *storage.TaskDelegationResult) {
	t.Helper()
	store, handler := taskAPI(t)
	ctx := context.Background()
	if err := store.InsertProject(ctx, storage.Project{Ident: "target", ChannelName: "none", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	actor := apiActor()
	rootReason, details := "user-directed", "Delegation scope"
	parent, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Parent", Reporter: actor.SessionID, RootReason: &rootReason, Details: &details}, actor)
	if err != nil {
		t.Fatal(err)
	}
	delegation, err := store.DelegateTask(ctx, storage.TaskDelegationInput{
		SourceProject: "tasks", TargetProject: "target", Title: "Initial", Reporter: actor.SessionID, ParentID: &parent.ID,
	}, actor)
	if err != nil {
		t.Fatal(err)
	}
	return store, handler, actor, parent, delegation
}

func TestDelegationUpdateHTTPAllowsTextEditsButKeepsOSOwnerCheck(t *testing.T) {
	store, handler, _, _, delegation := delegationUpdateAPIForTest(t)
	path := "/v1/projects/tasks/tasks/" + delegation.SourceTask.ID + "/delegation"
	textEdit := taskRequest(handler, http.MethodPatch, path, `{"title":"Editor update","description":"plain text edit"}`, nil)
	if textEdit.Code != http.StatusOK {
		t.Fatalf("ordinary human text edit was blocked: %d %s", textEdit.Code, textEdit.Body.String())
	}
	var receipt storage.TaskDelegationResult
	if err := json.Unmarshal(textEdit.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.SourceTask.Title != "Editor update (DELEGATED)" || receipt.TargetTask.Title != "Editor update" || receipt.SourceTask.Description == nil || *receipt.SourceTask.Description != "plain text edit" || receipt.TargetTask.Description == nil || *receipt.TargetTask.Description != "plain text edit" {
		t.Fatalf("text metadata was not mirrored: %+v", receipt)
	}

	beforeSource, err := store.Task(context.Background(), "tasks", delegation.SourceTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeTarget, err := store.Task(context.Background(), "target", delegation.TargetTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownerlessOSChange := taskRequest(handler, http.MethodPatch, path, `{"labels":["os:windows"]}`, nil)
	if ownerlessOSChange.Code != http.StatusConflict {
		t.Fatalf("OS requirement edit without owner returned %d: %s", ownerlessOSChange.Code, ownerlessOSChange.Body.String())
	}
	afterSource, err := store.Task(context.Background(), "tasks", delegation.SourceTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterTarget, err := store.Task(context.Background(), "target", delegation.TargetTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if beforeSource.Task.Title != afterSource.Task.Title || beforeTarget.Task.Title != afterTarget.Task.Title || len(beforeSource.Task.Labels) != len(afterSource.Task.Labels) || len(beforeTarget.Task.Labels) != len(afterTarget.Task.Labels) {
		t.Fatalf("rejected OS edit changed linked tasks: source=%+v target=%+v", afterSource.Task, afterTarget.Task)
	}
}

func TestTaskUpdateDelegationToolUsesCurrentConversationFence(t *testing.T) {
	store, _, actor, parent, delegation := delegationUpdateAPIForTest(t)
	conversation, err := store.CreateConversation(context.Background(), "tasks", parent.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(store, "unused")
	args := `{"name":"task_update_delegation","arguments":{"id":"` + delegation.SourceTask.ID + `","title":"MCP update","details":"literal spec","labels":[]}}`
	response := invokeTaskTool(t, a, actor, conversation.ID, args)
	if response.Code != http.StatusOK {
		t.Fatalf("task tool HTTP %d: %s", response.Code, response.Body.String())
	}
	var result storage.ToolResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.IsError {
		t.Fatalf("task tool result=%+v err=%v", result, err)
	}
	var receipt storage.TaskDelegationResult
	if len(result.Content) != 1 || json.Unmarshal([]byte(result.Content[0].Text), &receipt) != nil {
		t.Fatalf("task tool receipt: %+v", result)
	}
	if receipt.SourceTask.Title != "MCP update (DELEGATED)" || receipt.TargetTask.Title != "MCP update" || receipt.TargetTask.Details == nil || *receipt.TargetTask.Details != "literal spec" || len(receipt.SourceTask.Labels) != 0 {
		t.Fatalf("task tool did not return mirrored update: %+v", receipt)
	}

	current := *actor
	current.InstanceID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	if _, err := store.ResumeConversation(context.Background(), "tasks", conversation.ID, actor.InstanceID, &current); err != nil {
		t.Fatal(err)
	}
	stale := invokeTaskTool(t, a, actor, conversation.ID, args)
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale conversation update status=%d body=%s", stale.Code, stale.Body.String())
	}
}

func TestDelegationUpdateToolSchemaHasNullableFields(t *testing.T) {
	tool, ok := taskToolByName("task_update_delegation")
	if !ok {
		t.Fatal("task_update_delegation is not advertised")
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"title", "description", "details", "specification", "labels"} {
		var property struct {
			Type json.RawMessage `json:"type"`
		}
		if err := json.Unmarshal(schema.Properties[field], &property); err != nil || len(property.Type) == 0 || string(property.Type) != `"string"` && string(property.Type) != `"array"` && string(property.Type) != `["string","null"]` && string(property.Type) != `["array","null"]` {
			t.Errorf("%s schema does not allow source-compatible null/no-op: %s err=%v", field, schema.Properties[field], err)
		}
	}
}
