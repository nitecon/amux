package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/storage"
)

func TestReassignTaskHTTPRequiresCallerAndReturnsExactTask(t *testing.T) {
	store, handler := taskAPI(t)
	ctx := context.Background()
	actor := apiActor()
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Reassign", Reporter: "user"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	task, err = store.TransitionTask(ctx, "tasks", task.ID, "in_progress", actor)
	if err != nil {
		t.Fatal(err)
	}
	branch := "amux/" + task.ID
	if _, err := store.BindTaskCheckout(ctx, "tasks", task.ID, storage.TaskCheckoutBinding{
		Repository: "github.com/example/tasks", Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true,
	}, actor); err != nil {
		t.Fatal(err)
	}
	proof := storage.TaskHandoffProof{OperationID: uuid.NewString(), Revision: task.Revision, Repository: "github.com/example/tasks",
		Remote: "origin", Branch: branch, Commit: strings.Repeat("a", 40), Confirmed: true}
	targetOrigin := *apiActor()
	targetOrigin.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	targetOrigin.InstanceID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	identity := storage.TaskMachineTarget{MachineID: uuid.NewString(), Provider: targetOrigin.Provider}
	slot := 1
	if _, err := store.RegisterTarget(auth.WithEnrolledMachine(ctx, identity.MachineID), "tasks", storage.TargetRegistration{Origin: targetOrigin, Generation: targetOrigin.InstanceID, Slot: &slot}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	activity := time.Now().UnixMilli()
	if _, err := store.ReportPresence(ctx, storage.PresenceReport{Source: "handoff-target", Sequence: 1,
		Agents: []storage.PresenceAgent{{ProjectIdent: "tasks", Origin: targetOrigin, AutoAssign: true, ExecutionIdle: true, LastActivityAt: &activity}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID + "/reassign"
	body, err := json.Marshal(map[string]any{"target": identity, "proof": proof})
	if err != nil {
		t.Fatal(err)
	}
	if response := taskRequest(handler, http.MethodPost, path, string(body), nil); response.Code != http.StatusBadRequest {
		t.Fatalf("missing caller origin status=%d body=%s", response.Code, response.Body.String())
	}
	for _, invalid := range []string{`null`, `{}`, `{"target":null}`, `{"target":{"origin":{},"generation":"` + targetOrigin.InstanceID + `"}}`, `{"target":{"origin":{},"generation":"` + targetOrigin.InstanceID + `"},"extra":true}`} {
		if response := taskRequest(handler, http.MethodPost, path, invalid, actor); response.Code != http.StatusBadRequest {
			t.Errorf("invalid request %s status=%d body=%s", invalid, response.Code, response.Body.String())
		}
	}
	other := *actor
	other.InstanceID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	if response := taskRequest(handler, http.MethodPost, path, string(body), &other); response.Code != http.StatusConflict {
		t.Fatalf("wrong caller origin status=%d body=%s", response.Code, response.Body.String())
	}
	stale := identity
	stale.MachineID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	staleBody, err := json.Marshal(map[string]any{"target": stale, "proof": proof})
	if err != nil {
		t.Fatal(err)
	}
	if response := taskRequest(handler, http.MethodPost, path, string(staleBody), actor); response.Code != http.StatusConflict {
		t.Fatalf("stale target generation status=%d body=%s", response.Code, response.Body.String())
	}
	response := taskRequest(handler, http.MethodPost, path, string(body), actor)
	if response.Code != http.StatusOK {
		t.Fatalf("reassign status=%d body=%s", response.Code, response.Body.String())
	}
	var updated storage.Task
	if err := json.Unmarshal(response.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.ID != task.ID || updated.Status != "todo" || updated.OwnerOrigin != nil {
		t.Fatalf("reassignment response=%+v", updated)
	}
	var routing struct {
		Mode   string                    `json:"mode"`
		Target storage.TaskMachineTarget `json:"target"`
	}
	if err := json.Unmarshal(updated.Routing, &routing); err != nil || routing.Mode != "machine" || routing.Target != identity {
		t.Fatalf("reassignment route=%s err=%v", updated.Routing, err)
	}
	claimPath := strings.TrimSuffix(path, "/reassign")
	const claim = `{"status":"in_progress"}`
	if response := taskRequest(handler, http.MethodPatch, claimPath, claim, actor); response.Code != http.StatusConflict {
		t.Fatalf("former owner claim status=%d body=%s", response.Code, response.Body.String())
	}
	if err := store.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	response = taskRequest(handler, http.MethodPatch, claimPath, claim, &targetOrigin)
	if response.Code != http.StatusOK {
		t.Fatalf("recipient claim status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestReassignTaskHTTPUsesBearerAuthentication(t *testing.T) {
	_, handler := taskAPI(t)
	request := httptest.NewRequest(http.MethodPost, "/v1/projects/tasks/tasks/00000000-0000-4000-8000-000000000001/reassign", strings.NewReader(`{"target":{}}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestHumanAssignTaskHTTPRequiresLiveCompatibleTargetAndAuditsUser(t *testing.T) {
	store, handler := taskAPI(t)
	ctx := context.Background()
	actor := apiActor()
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Manual assign", Reporter: "user"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	targetOrigin := *apiActor()
	targetOrigin.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	targetOrigin.InstanceID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	identity := storage.TaskMachineTarget{MachineID: uuid.NewString(), Provider: targetOrigin.Provider}
	slot := 1
	now := time.Now().UTC()
	if _, err := store.RegisterTarget(auth.WithEnrolledMachine(ctx, identity.MachineID), "tasks", storage.TargetRegistration{Origin: targetOrigin, Generation: targetOrigin.InstanceID, Slot: &slot}, now); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"target": identity})
	path := "/v1/projects/tasks/tasks/" + task.ID + "/assign"

	withAgent := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	withAgent.Header.Set("Authorization", "Bearer task-key")
	withAgent.Header.Set("X-Agent-Session-Id", actor.SessionID)
	withAgent.Header.Set("X-Agent-Instance-Id", actor.InstanceID)
	withAgent.Header.Set("X-Agent-Provider", actor.Provider)
	withAgent.Header.Set("X-Agent-Os", actor.OS)
	agentResponse := httptest.NewRecorder()
	handler.ServeHTTP(agentResponse, withAgent)
	if agentResponse.Code != http.StatusBadRequest {
		t.Fatalf("agent identity status=%d body=%s", agentResponse.Code, agentResponse.Body.String())
	}

	stale := identity
	stale.MachineID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	staleBody, _ := json.Marshal(map[string]any{"target": stale})
	if response := taskRequest(handler, http.MethodPost, path, string(staleBody), nil); response.Code != http.StatusConflict {
		t.Fatalf("stale target status=%d body=%s", response.Code, response.Body.String())
	}

	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	request.Header.Set("Authorization", "Bearer task-key")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Agent-Id", "_default")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("human assignment status=%d body=%s", response.Code, response.Body.String())
	}
	var assigned storage.Task
	if err := json.Unmarshal(response.Body.Bytes(), &assigned); err != nil || assigned.OwnerOrigin != nil {
		t.Fatalf("assigned task=%+v decode err=%v", assigned, err)
	}
	detail, err := store.TaskRecent(ctx, "tasks", task.ID, nil)
	if err != nil || len(detail.Comments) == 0 {
		t.Fatal(err)
	}
	comment := detail.Comments[0]
	if comment.Author != "user" || comment.AuthorType != "user" || !strings.Contains(comment.Content, "Previous assignment:") || !strings.Contains(comment.Content, identity.MachineID) {
		t.Fatalf("assignment audit comment=%+v", comment)
	}
}
