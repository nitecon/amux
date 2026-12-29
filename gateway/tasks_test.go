package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func taskAPI(t *testing.T) (*storage.Store, http.Handler) {
	t.Helper()
	s, err := openGatewayFixture(context.Background(), filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.InsertProject(context.Background(), storage.Project{Ident: "tasks", ChannelName: "none", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(s, "task-key")
	if err != nil {
		t.Fatal(err)
	}
	return s, h
}
func taskRequest(h http.Handler, method, path, body string, actor *agent.Origin) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer task-key")
	req.Header.Set("Content-Type", "application/json")
	if actor != nil {
		req.Header.Set("X-Agent-Session-Id", actor.SessionID)
		req.Header.Set("X-Agent-Instance-Id", actor.InstanceID)
		req.Header.Set("X-Agent-Provider", actor.Provider)
		req.Header.Set("X-Agent-OS", actor.OS)
		req.Header.Set("X-Agent-Id", "worker")
	}
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	return res
}
func apiActor() *agent.Origin {
	return &agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
}

// Rust task_events.rs::origin_headers_are_all_or_none_and_validated, extended for required Antigravity support.
func TestAgentOriginHeaders(t *testing.T) {
	h := http.Header{}
	if actor, err := agentOrigin(h); err != nil || actor != nil {
		t.Fatalf("anonymous %+v, %v", actor, err)
	}
	h.Set("X-Agent-Session-Id", apiActor().SessionID)
	if _, err := agentOrigin(h); err == nil {
		t.Fatal("partial actor accepted")
	}
	h.Set("X-Agent-Instance-Id", apiActor().InstanceID)
	h.Set("X-Agent-Provider", "codex")
	h.Set("X-Agent-OS", "linux")
	actor, err := agentOrigin(h)
	if err != nil || *actor != *apiActor() {
		t.Fatalf("actor %+v, %v", actor, err)
	}
	for name, value := range map[string]string{"X-Agent-Session-Id": "not-uuid", "X-Agent-Instance-Id": "", "X-Agent-Provider": "other", "X-Agent-OS": "other"} {
		bad := h.Clone()
		bad.Set(name, value)
		if _, err := agentOrigin(bad); err == nil {
			t.Fatalf("bad %s accepted", name)
		}
	}
	duplicate := h.Clone()
	duplicate.Add("X-Agent-Session-Id", apiActor().SessionID)
	if _, err := agentOrigin(duplicate); err == nil {
		t.Fatal("duplicate actor accepted")
	}
	h.Set("X-Agent-Provider", "antigravity")
	if _, err := agentOrigin(h); err != nil {
		t.Fatal(err)
	}
}

func TestTasksAPIAndOwnership(t *testing.T) {
	store, h := taskAPI(t)
	actor := apiActor()
	rejected := taskRequest(h, "POST", "/v1/projects/tasks/tasks", `{"title":"Unexplained root"}`, actor)
	if rejected.Code != 400 {
		t.Fatalf("unexplained root %d %s", rejected.Code, rejected.Body.String())
	}
	created := taskRequest(h, "POST", "/v1/projects/tasks/tasks", `{"title":"Work","root_reason":"user-directed","specification":"Port task contracts"}`, actor)
	if created.Code != 200 {
		t.Fatalf("creation %d %s", created.Code, created.Body.String())
	}
	var task storage.Task
	if err := json.Unmarshal(created.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	if task.OwnerOrigin == nil || task.OwnerOrigin.SessionID != actor.SessionID {
		t.Fatalf("submitter reservation %+v", task)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID
	if res := taskRequest(h, "PATCH", path, `{"status":"in_progress"}`, actor); res.Code != 200 {
		t.Fatalf("claim %d %s", res.Code, res.Body.String())
	}
	other := *actor
	other.InstanceID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	if res := taskRequest(h, "PATCH", path, `{"status":"todo"}`, &other); res.Code != 409 {
		t.Fatalf("other instance released %d %s", res.Code, res.Body.String())
	}
	if res := taskRequest(h, "POST", path+"/comments", `{"content":"Reviewing the changes"}`, &other); res.Code != 200 {
		t.Fatalf("comment %d %s", res.Code, res.Body.String())
	}
	if res := taskRequest(h, "PATCH", path, `{"status":"todo"}`, actor); res.Code != 409 {
		t.Fatalf("release omitted file confirmation %d %s", res.Code, res.Body.String())
	}
	if res := taskRequest(h, "PATCH", path, `{"status":"todo","changeset":null}`, actor); res.Code != 200 {
		t.Fatalf("release %d %s", res.Code, res.Body.String())
	}
	if res := taskRequest(h, "PATCH", path, `{"status":"done"}`, actor); res.Code != 409 {
		t.Fatalf("completion bypassed file confirmation %d %s", res.Code, res.Body.String())
	}
	detail := taskRequest(h, "GET", path, "", nil)
	if detail.Code != 200 {
		t.Fatalf("detail %d %s", detail.Code, detail.Body.String())
	}
	list := taskRequest(h, "GET", "/v1/projects/tasks/tasks", "", nil)
	if list.Code != 200 || !strings.Contains(list.Body.String(), task.ID) {
		t.Fatalf("list %d %s", list.Code, list.Body.String())
	}
	events, err := store.TaskEvents(context.Background(), storage.EventQuery{})
	if err != nil || len(events) != 4 || events[0].Kind != "task_unclaimed" {
		t.Fatalf("journal %+v, %v", events, err)
	}
}

func TestHumanTaskClaimAndRelease(t *testing.T) {
	_, h := taskAPI(t)
	res := taskRequest(h, "POST", "/v1/projects/tasks/tasks", `{"title":"Human work"}`, nil)
	if res.Code != 200 {
		t.Fatal(res.Body.String())
	}
	var task storage.Task
	if err := json.Unmarshal(res.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID
	for _, status := range []string{"in_progress", "todo"} {
		res := taskRequest(h, "PATCH", path, `{"status":"`+status+`"}`, nil)
		if res.Code != 200 {
			t.Fatalf("human %s failed: %d %s", status, res.Code, res.Body.String())
		}
	}
}

func TestTaskDetailFlatShapeAndCommentLimits(t *testing.T) {
	_, h := taskAPI(t)
	created := taskRequest(h, "POST", "/v1/projects/tasks/tasks", `{"title":"History","specification":"Keep the full thread"}`, nil)
	var task storage.Task
	if err := json.Unmarshal(created.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID
	for _, text := range []string{"First", "Second", "Third"} {
		res := taskRequest(h, "POST", path+"/comments", `{"content":"`+text+`"}`, nil)
		if res.Code != 200 {
			t.Fatal(res.Body.String())
		}
	}
	detail := taskRequest(h, "GET", path+"?comments=2", "", nil)
	var result struct {
		ID            string                `json:"id"`
		Specification *string               `json:"specification"`
		Comments      []storage.TaskComment `json:"comments"`
		Count         int64                 `json:"comment_count"`
	}
	if err := json.Unmarshal(detail.Body.Bytes(), &result); err != nil || result.ID != task.ID || result.Specification == nil || *result.Specification != "Keep the full thread" || result.Count != 3 || len(result.Comments) != 2 || result.Comments[0].Content != "Second" {
		t.Fatalf("detail shape %+v, %v", result, err)
	}
	if res := taskRequest(h, "POST", path+"/comments", `{"content":"  "}`, nil); res.Code != 400 {
		t.Fatalf("empty comment accepted: %d", res.Code)
	}
	oversized, _ := json.Marshal(map[string]string{"content": strings.Repeat("x", 65537)})
	if res := taskRequest(h, "POST", path+"/comments", string(oversized), nil); res.Code != 413 {
		t.Fatalf("oversized comment accepted: %d", res.Code)
	}
}

func TestFreshServerRegistersNativeProjectAndCreatesTask(t *testing.T) {
	store, err := openGatewayFixture(context.Background(), filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h, err := NewHandler(store, "task-key")
	if err != nil {
		t.Fatal(err)
	}
	res := taskRequest(h, "POST", "/v1/projects", `{"ident":"Fresh Project"}`, nil)
	if res.Code != 200 {
		t.Fatalf("registration %d %s", res.Code, res.Body.String())
	}
	var project struct {
		Ident, Kind string
		RoomID      string `json:"room_id"`
		Channel     string `json:"channel_name"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &project); err != nil || project.Ident != "fresh-project" || project.Kind != "adhoc" || project.RoomID != "fresh-project" || project.Channel != "internal" {
		t.Fatalf("native project %+v, %v", project, err)
	}
	res = taskRequest(h, "POST", "/v1/projects/fresh-project/tasks", `{"title":"First task"}`, nil)
	if res.Code != 200 {
		t.Fatalf("first task %d %s", res.Code, res.Body.String())
	}
	res = taskRequest(h, "POST", "/v1/projects", `{"ident":"Fresh Project","repo_url":"https://github.com/owner/fresh-project.git"}`, nil)
	if res.Code != 200 {
		t.Fatal(res.Body.String())
	}
	saved, err := store.Project(context.Background(), "fresh-project")
	if err != nil || saved.CanonicalRemote == nil || *saved.CanonicalRemote != "github.com/owner/fresh-project" {
		t.Fatalf("registration did not backfill: %+v, %v", saved, err)
	}
}

const routedProjectRemote = "github.com/acme/example"

func routedCreateFixture(t *testing.T) (*storage.Store, http.Handler, storage.TaskMachineTarget) {
	t.Helper()
	store, handler := taskAPI(t)
	remote := routedProjectRemote
	if err := store.InsertProject(context.Background(), storage.Project{Ident: "routed", ChannelName: "routed", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	endpoint := "/v1/projects/routed/task-targets"
	if response := routedCreateRequest(handler, http.MethodGet, endpoint, "", nil, false); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated target directory status=%d", response.Code)
	}
	if response := taskRequest(handler, http.MethodPost, endpoint, `{"generation":"cccccccc-cccc-4ccc-8ccc-cccccccccccc","canonical_remote":"github.com/acme/example"}`, nil); response.Code != http.StatusBadRequest {
		t.Fatalf("human target registration status=%d body=%s", response.Code, response.Body.String())
	}
	wrong := taskRequest(handler, http.MethodPost, endpoint, `{"generation":"cccccccc-cccc-4ccc-8ccc-cccccccccccc","canonical_remote":"github.com/elsewhere/repo"}`, apiActor())
	if wrong.Code != http.StatusConflict {
		t.Fatalf("wrong bound target registration status=%d body=%s", wrong.Code, wrong.Body.String())
	}
	origin := apiActor()
	origin.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	slot := 1
	target := storage.TaskMachineTarget{MachineID: origin.SessionID, Provider: origin.Provider}
	if _, err := store.RegisterTarget(auth.WithEnrolledMachine(t.Context(), target.MachineID), "routed", storage.TargetRegistration{
		Origin: *origin, Generation: origin.InstanceID, CanonicalRemote: &remote, Slot: &slot,
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	response := taskRequest(handler, http.MethodGet, endpoint, "", nil)
	var directory storage.TargetDirectory
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &directory) != nil || len(directory.Targets) != 1 || directory.CanonicalRemote == nil || *directory.CanonicalRemote != routedProjectRemote {
		t.Fatalf("target directory status=%d body=%s", response.Code, response.Body.String())
	}
	return store, handler, target
}

func TestRoutedTaskCreateHumanSessionUsesBearerAuditAndCanonicalBinding(t *testing.T) {
	store, handler, target := routedCreateFixture(t)
	body := `{"title":"Human routed task","canonical_remote":"https://github.com/acme/example.git","routing":{"mode":"machine","target":` + mustJSON(t, target) + `}}`
	created := taskRequest(handler, http.MethodPost, "/v1/projects/routed/tasks", body, nil)
	if created.Code != http.StatusOK {
		t.Fatalf("routed human create: %d %s", created.Code, created.Body.String())
	}
	var task storage.Task
	if err := json.Unmarshal(created.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	if task.Reporter != "user" || task.Status != "todo" || task.StartedAt != nil || task.OwnerOrigin != nil || string(task.Routing) != (mustJSON(t, storage.TaskRouting{Mode: "machine", Target: &target})) {
		t.Fatalf("routed human task snapshot: %+v, routing=%s", task, task.Routing)
	}
	events, err := store.TaskEvents(context.Background(), storage.EventQuery{TaskID: &task.ID})
	if err != nil || len(events) != 1 || events[0].Origin != nil {
		t.Fatalf("human create audit should be one event with no native origin: %+v err=%v", events, err)
	}
	reassigned := taskRequest(handler, http.MethodPost, "/v1/projects/routed/tasks/"+task.ID+"/reassign", `{"target":`+mustJSON(t, target)+`}`, apiActor())
	if reassigned.Code != http.StatusConflict {
		t.Fatalf("unconfirmed reassign after human create: %d %s", reassigned.Code, reassigned.Body.String())
	}
	destinationRemote := "github.com/acme/destination"
	if err := store.InsertProject(context.Background(), storage.Project{Ident: "destination", ChannelName: "destination", Kind: "repo", CanonicalRemote: &destinationRemote}); err != nil {
		t.Fatal(err)
	}
	foreignRoute := taskRequest(handler, http.MethodPost, "/v1/projects/destination/tasks", `{"title":"Wrong project","canonical_remote":"github.com/acme/destination","routing":{"mode":"machine","target":`+mustJSON(t, target)+`}}`, nil)
	if foreignRoute.Code != http.StatusConflict {
		t.Fatalf("cross-project target route status=%d body=%s", foreignRoute.Code, foreignRoute.Body.String())
	}
	beforeTasks, beforeEvents := routedCreateCounts(t, handler, store)
	wrong := taskRequest(handler, http.MethodPost, "/v1/projects/routed/tasks", `{"title":"Wrong repository","canonical_remote":"github.com/elsewhere/repo","routing":{"mode":"machine","target":`+mustJSON(t, target)+`}}`, nil)
	if wrong.Code != http.StatusConflict {
		t.Fatalf("canonical mismatch status=%d body=%s", wrong.Code, wrong.Body.String())
	}
	afterTasks, afterEvents := routedCreateCounts(t, handler, store)
	if beforeTasks != afterTasks || beforeEvents != afterEvents {
		t.Fatalf("canonical mismatch partially created task/event: tasks %d->%d events %d->%d", beforeTasks, afterTasks, beforeEvents, afterEvents)
	}
	origin := *apiActor()
	origin.SessionID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	slot := 1
	remote := routedProjectRemote
	if _, err := store.RegisterTarget(auth.WithEnrolledMachine(t.Context(), target.MachineID), "routed", storage.TargetRegistration{
		Origin: origin, Generation: origin.InstanceID, CanonicalRemote: &remote, Slot: &slot,
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	fresh := taskRequest(handler, http.MethodPost, "/v1/projects/routed/tasks", body, nil)
	if fresh.Code != http.StatusOK {
		t.Fatalf("replacement session invalidated machine route: %d %s", fresh.Code, fresh.Body.String())
	}
	beforeTasks, beforeEvents = routedCreateCounts(t, handler, store)
	for _, session := range []string{target.MachineID, origin.SessionID} {
		origin.SessionID = session
		if _, err := store.RegisterTarget(auth.WithEnrolledMachine(t.Context(), target.MachineID), "routed", storage.TargetRegistration{
			Origin: origin, Generation: origin.InstanceID, CanonicalRemote: &remote, Slot: &slot,
		}, time.Now().Add(-3*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	directory := taskRequest(handler, http.MethodGet, "/v1/projects/routed/task-targets", "", nil)
	var targets storage.TargetDirectory
	if directory.Code != http.StatusOK || json.Unmarshal(directory.Body.Bytes(), &targets) != nil || len(targets.Targets) != 0 {
		t.Fatalf("expired target directory status=%d targets=%+v body=%s", directory.Code, targets.Targets, directory.Body.String())
	}
	expiredBody := `{"title":"Expired target","canonical_remote":"github.com/acme/example","routing":{"mode":"machine","target":` + mustJSON(t, target) + `}}`
	expired := taskRequest(handler, http.MethodPost, "/v1/projects/routed/tasks", expiredBody, nil)
	if expired.Code != http.StatusConflict {
		t.Fatalf("expired target create status=%d body=%s", expired.Code, expired.Body.String())
	}
	afterExpiredTasks, afterExpiredEvents := routedCreateCounts(t, handler, store)
	if beforeTasks != afterExpiredTasks || beforeEvents != afterExpiredEvents {
		t.Fatalf("expired target partially created task/event: tasks %d->%d events %d->%d", beforeTasks, afterExpiredTasks, beforeEvents, afterExpiredEvents)
	}
}

func TestRoutedTaskCreateNativeAutoKeepsSingleCreationAudit(t *testing.T) {
	store, handler, _ := routedCreateFixture(t)
	body := `{"title":"Native automatic task","root_reason":"user-directed","specification":"Create the requested work","canonical_remote":"github.com/acme/example","routing":{"mode":"auto"}}`
	created := taskRequest(handler, http.MethodPost, "/v1/projects/routed/tasks", body, apiActor())
	if created.Code != http.StatusOK {
		t.Fatalf("native auto create: %d %s", created.Code, created.Body.String())
	}
	var task storage.Task
	if err := json.Unmarshal(created.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	if task.OwnerOrigin == nil || *task.OwnerOrigin != *apiActor() || string(task.Routing) != `{"mode":"auto"}` {
		t.Fatalf("native auto assignment: owner=%+v routing=%s", task.OwnerOrigin, task.Routing)
	}
	events, err := store.TaskEvents(context.Background(), storage.EventQuery{TaskID: &task.ID})
	if err != nil {
		t.Fatalf("read native create audit: %v", err)
	}
	createdEvents := 0
	for _, event := range events {
		if event.Kind != "task_created" {
			continue
		}
		createdEvents++
		if event.Origin == nil || *event.Origin != *apiActor() {
			t.Errorf("native creation audit origin=%+v", event.Origin)
		}
	}
	if createdEvents != 1 {
		t.Fatalf("native create must produce one creation event, events=%+v err=%v", events, err)
	}
}

func TestRoutedTaskCreateNativeModesAndBroadcastHasSingleWinner(t *testing.T) {
	store, handler, _ := routedCreateFixture(t)
	first := apiActor()
	second := *first
	second.InstanceID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	for _, mode := range []string{"unassigned", "broadcast"} {
		body := `{"title":"` + mode + ` task","root_reason":"user-directed","specification":"Create the requested work","canonical_remote":"github.com/acme/example","routing":{"mode":"` + mode + `"}}`
		created := taskRequest(handler, http.MethodPost, "/v1/projects/routed/tasks", body, first)
		if created.Code != http.StatusOK {
			t.Fatalf("native %s create: %d %s", mode, created.Code, created.Body.String())
		}
		var task storage.Task
		if err := json.Unmarshal(created.Body.Bytes(), &task); err != nil {
			t.Fatal(err)
		}
		if task.OwnerOrigin != nil || task.OwnerAgentID != nil || string(task.Routing) != `{"mode":"`+mode+`"}` {
			t.Fatalf("%s routing should remain unassigned at creation: owner=%+v routing=%s", mode, task.OwnerOrigin, task.Routing)
		}
		if mode == "broadcast" {
			path := "/v1/projects/routed/tasks/" + task.ID
			claim := taskRequest(handler, http.MethodPatch, path, `{"status":"in_progress"}`, first)
			if claim.Code != http.StatusOK {
				t.Fatalf("broadcast first claim: %d %s", claim.Code, claim.Body.String())
			}
			secondClaim := taskRequest(handler, http.MethodPatch, path, `{"status":"in_progress"}`, &second)
			if secondClaim.Code != http.StatusConflict {
				t.Fatalf("broadcast second claimant status=%d body=%s", secondClaim.Code, secondClaim.Body.String())
			}
		}
	}
	beforeTasks, beforeEvents := routedCreateCounts(t, handler, store)
	bad := taskRequest(handler, http.MethodPost, "/v1/projects/routed/tasks", `{"title":"bad mode","root_reason":"user-directed","specification":"Create the requested work","canonical_remote":"github.com/acme/example","routing":{"mode":"invented"}}`, first)
	if bad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unsupported routing status=%d body=%s", bad.Code, bad.Body.String())
	}
	afterTasks, afterEvents := routedCreateCounts(t, handler, store)
	if beforeTasks != afterTasks || beforeEvents != afterEvents {
		t.Fatalf("unsupported route partially created task/event: tasks %d->%d events %d->%d", beforeTasks, afterTasks, beforeEvents, afterEvents)
	}
	beforeTasks, beforeEvents = routedCreateCounts(t, handler, store)
	wrongBinding := taskRequest(handler, http.MethodPost, "/v1/projects/routed/tasks", `{"title":"wrong bound broadcast","routing":{"mode":"broadcast"},"canonical_remote":"github.com/elsewhere/repo"}`, nil)
	if wrongBinding.Code != http.StatusConflict {
		t.Fatalf("broadcast canonical mismatch status=%d body=%s", wrongBinding.Code, wrongBinding.Body.String())
	}
	afterTasks, afterEvents = routedCreateCounts(t, handler, store)
	if beforeTasks != afterTasks || beforeEvents != afterEvents {
		t.Fatalf("broadcast canonical mismatch partially created task/event: tasks %d->%d events %d->%d", beforeTasks, afterTasks, beforeEvents, afterEvents)
	}
}

func TestRoutedTaskCreateRequiresRepoBindingButAllowsUnboundAdhoc(t *testing.T) {
	store, handler, _ := routedCreateFixture(t)
	repoMissing := taskRequest(handler, http.MethodPost, "/v1/projects/routed/tasks", `{"title":"missing repo binding","routing":{"mode":"broadcast"}}`, nil)
	if repoMissing.Code != http.StatusConflict {
		t.Fatalf("repo without canonical binding status=%d body=%s", repoMissing.Code, repoMissing.Body.String())
	}
	if err := store.InsertProject(context.Background(), storage.Project{Ident: "local", ChannelName: "local", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	adhoc := taskRequest(handler, http.MethodPost, "/v1/projects/local/tasks", `{"title":"local broadcast","routing":{"mode":"broadcast"}}`, nil)
	if adhoc.Code != http.StatusOK {
		t.Fatalf("unbound adhoc route status=%d body=%s", adhoc.Code, adhoc.Body.String())
	}
}

func routedCreateCounts(t *testing.T, handler http.Handler, store *storage.Store) (int, int) {
	t.Helper()
	response := taskRequest(handler, http.MethodGet, "/v1/projects/routed/tasks?status=todo,in_progress,user_review,done,cancelled&include_stale=true", "", nil)
	var tasks []storage.TaskSummary
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &tasks) != nil {
		t.Fatalf("list routed tasks: %d %s", response.Code, response.Body.String())
	}
	project := "routed"
	events, err := store.TaskEvents(context.Background(), storage.EventQuery{Project: &project})
	if err != nil {
		t.Fatal(err)
	}
	return len(tasks), len(events)
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func routedCreateRequest(handler http.Handler, method, path, body string, actor *agent.Origin, bearer bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer {
		req.Header.Set("Authorization", "Bearer task-key")
	}
	if actor != nil {
		req.Header.Set("X-Agent-Session-Id", actor.SessionID)
		req.Header.Set("X-Agent-Instance-Id", actor.InstanceID)
		req.Header.Set("X-Agent-Provider", actor.Provider)
		req.Header.Set("X-Agent-OS", actor.OS)
		req.Header.Set("X-Agent-Id", "worker")
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

// Rust routes.rs::update_task_handler: nullable fields and specification alias.
func TestTaskMetadataPatchNullableFieldsAndCombinedSnapshot(t *testing.T) {
	s, h := taskAPI(t)
	task, err := s.InsertTask(context.Background(), storage.TaskInsert{Project: "tasks", Title: "Before", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID
	response := taskRequest(h, http.MethodPatch, path, `{"title":"After","goal":" focused ","description":"Context","details":"old alias","specification":"Plan","hostname":"worker-host","labels":["documentation"],"rank":12}`, nil)
	if response.Code != 200 {
		t.Fatalf("metadata patch: %d %s", response.Code, response.Body)
	}
	var updated storage.Task
	if err := json.Unmarshal(response.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Title != "After" || updated.Goal == nil || *updated.Goal != "focused" || updated.Details == nil || *updated.Details != "Plan" || updated.Rank != 12 || updated.Hostname == nil || *updated.Hostname != "worker-host" {
		t.Fatalf("metadata: %+v", updated)
	}
	response = taskRequest(h, http.MethodPatch, path, `{"status":"done","title":"Completed title","goal":null,"description":null,"specification":null,"hostname":null,"rank":23}`, nil)
	if response.Code != 200 {
		t.Fatalf("combined patch: %d %s", response.Code, response.Body)
	}
	detail, err := s.Task(context.Background(), "tasks", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Task.Goal != nil || detail.Task.Description != nil || detail.Task.Details != nil || detail.Task.Hostname != nil || detail.Task.Status != "done" {
		t.Fatalf("nullable fields not cleared: %+v", detail.Task)
	}
	events, err := s.TaskEvents(context.Background(), storage.EventQuery{TaskID: &task.ID})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Kind == "task_completed" {
			var snapshot storage.Task
			if err := json.Unmarshal(event.Task, &snapshot); err != nil {
				t.Fatal(err)
			}
			if snapshot.Title != "Completed title" || snapshot.Rank != 23 {
				t.Fatalf("partial event snapshot: %+v", snapshot)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("missing completion event")
	}
}

func TestTaskMetadataPatchRejectsMalformedNullableFields(t *testing.T) {
	s, h := taskAPI(t)
	task, err := s.InsertTask(context.Background(), storage.TaskInsert{Project: "tasks", Title: "Before", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"goal":3}`, `{"description":[]}`, `{"details":{}}`, `{"specification":false}`, `{"hostname":4}`, `{"goal":"bad\nvalue"}`, `{"labels":[null]}`, `{"status":""}`, `{"status":false}`, `{"owner_agent_id":"unsupported-alias"}`} {
		response := taskRequest(h, http.MethodPatch, "/v1/projects/tasks/tasks/"+task.ID, body, nil)
		if response.Code != 400 {
			t.Errorf("%s: %d %s", body, response.Code, response.Body)
		}
	}
}

// Rust routes.rs::task_goal_claims_require_matching_context_and_can_be_cleared.
func TestTaskMetadataGoalChangesNeedSelectedGoalAndExactOwner(t *testing.T) {
	s, h := taskAPI(t)
	goal := "release"
	task, err := s.InsertTask(context.Background(), storage.TaskInsert{Project: "tasks", Title: "Scoped", Reporter: "user", Goal: &goal}, apiActor())
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID
	patch := func(actor *agent.Origin, selected string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(`{"goal":null}`))
		req.Header.Set("Authorization", "Bearer task-key")
		req.Header.Set("X-Agent-Session-Id", actor.SessionID)
		req.Header.Set("X-Agent-Instance-Id", actor.InstanceID)
		req.Header.Set("X-Agent-Provider", actor.Provider)
		req.Header.Set("X-Agent-OS", actor.OS)
		req.Header.Set("X-Task-Goal", selected)
		response := httptest.NewRecorder()
		h.ServeHTTP(response, req)
		return response
	}
	peer := *apiActor()
	peer.InstanceID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	for _, attempt := range []struct {
		actor *agent.Origin
		goal  string
	}{{&peer, goal}, {apiActor(), "different"}, {apiActor(), ""}} {
		response := patch(attempt.actor, attempt.goal)
		if response.Code != 409 {
			t.Fatalf("goal guard: %d %s", response.Code, response.Body)
		}
	}
	response := patch(apiActor(), goal)
	if response.Code != 200 {
		t.Fatalf("owner clear goal: %d %s", response.Code, response.Body)
	}
	detail, err := s.Task(context.Background(), "tasks", task.ID)
	if err != nil || detail.Task.Goal != nil {
		t.Fatalf("goal not cleared: %+v %v", detail, err)
	}
}

func TestTaskMetadataReviewLabelsAndOSChangesRemainGuarded(t *testing.T) {
	s, h := taskAPI(t)
	ctx := context.Background()
	task, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Move hosts", Reporter: "user"}, apiActor())
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID
	rejected := taskRequest(h, http.MethodPatch, path, `{"labels":["os:windows"],"status":"in_progress"}`, apiActor())
	if rejected.Code != 409 {
		t.Fatalf("combined OS transition: %d %s", rejected.Code, rejected.Body)
	}
	changed := taskRequest(h, http.MethodPatch, path, `{"labels":["os:windows"]}`, apiActor())
	if changed.Code != 200 {
		t.Fatalf("OS update: %d %s", changed.Code, changed.Body)
	}
	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Task.Status != "todo" || detail.Task.OwnerOrigin != nil || detail.Task.OwnerAgentID != nil || detail.Task.StartedAt != nil {
		t.Fatalf("incompatible owner retained: %+v", detail.Task)
	}

	source, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Review source", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	completed := taskRequest(h, http.MethodPatch, "/v1/projects/tasks/tasks/"+source.ID, `{"status":"done","changeset":["main.go"]}`, nil)
	if completed.Code != 200 {
		t.Fatalf("source completion: %d %s", completed.Code, completed.Body)
	}
	tasks, err := s.Tasks(ctx, "tasks", []string{"todo"}, true)
	if err != nil {
		t.Fatal(err)
	}
	review := ""
	for _, candidate := range tasks {
		for _, label := range candidate.Labels {
			if label == "task-review" {
				review = candidate.ID
				break
			}
		}
	}
	if review == "" {
		t.Fatal("missing generated review")
	}
	for _, actor := range []*agent.Origin{nil, apiActor()} {
		response := taskRequest(h, http.MethodPatch, "/v1/projects/tasks/tasks/"+review, `{"labels":[]}`, actor)
		if response.Code != 409 {
			t.Fatalf("review label mutation: %d %s", response.Code, response.Body)
		}
	}
}

func TestTaskMetadataReviewActionOnlyRequiresUserDecision(t *testing.T) {
	s, h := taskAPI(t)
	task, err := s.InsertTask(context.Background(), storage.TaskInsert{Project: "tasks", Title: "Decision", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID
	parked := taskRequest(h, http.MethodPatch, path, `{"status":"user_review","review_action":"Choose date"}`, nil)
	if parked.Code != 200 {
		t.Fatalf("park: %d %s", parked.Code, parked.Body)
	}
	denied := taskRequest(h, http.MethodPatch, path, `{"review_action":"Approve release"}`, apiActor())
	if denied.Code != 409 {
		t.Fatalf("agent decision change: %d %s", denied.Code, denied.Body)
	}
	changed := taskRequest(h, http.MethodPatch, path, `{"review_action":"Approve release"}`, nil)
	if changed.Code != 200 {
		t.Fatalf("user decision edit: %d %s", changed.Code, changed.Body)
	}
	detail, err := s.Task(context.Background(), "tasks", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Task.Status != "user_review" || detail.Task.ReviewAction == nil || *detail.Task.ReviewAction != "Approve release" {
		t.Fatalf("action edit lost: %+v", detail.Task)
	}
	unchanged := taskRequest(h, http.MethodPatch, path, `{}`, nil)
	if unchanged.Code != 200 {
		t.Fatalf("empty patch contract: %d %s", unchanged.Code, unchanged.Body)
	}
}

func TestTaskMetadataGoalAndClaimUseExistingGoalContext(t *testing.T) {
	s, h := taskAPI(t)
	goal := "current"
	task, err := s.InsertTask(context.Background(), storage.TaskInsert{Project: "tasks", Title: "Move queue", Reporter: "user", Goal: &goal}, apiActor())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPatch, "/v1/projects/tasks/tasks/"+task.ID, strings.NewReader(`{"status":"in_progress","goal":"next"}`))
	req.Header.Set("Authorization", "Bearer task-key")
	actor := apiActor()
	req.Header.Set("X-Agent-Session-Id", actor.SessionID)
	req.Header.Set("X-Agent-Instance-Id", actor.InstanceID)
	req.Header.Set("X-Agent-Provider", actor.Provider)
	req.Header.Set("X-Agent-OS", actor.OS)
	req.Header.Set("X-Task-Goal", goal)
	response := httptest.NewRecorder()
	h.ServeHTTP(response, req)
	if response.Code != 200 {
		t.Fatalf("authorized combined goal/claim: %d %s", response.Code, response.Body)
	}
	detail, err := s.Task(context.Background(), "tasks", task.ID)
	if err != nil || detail.Task.Status != "in_progress" || detail.Task.Goal == nil || *detail.Task.Goal != "next" {
		t.Fatalf("combined goal/claim result: %+v %v", detail, err)
	}
}

func TestTaskMetadataGuidedCompletionDoesNotCommitPreview(t *testing.T) {
	s, h := taskAPI(t)
	task, err := s.InsertTask(context.Background(), storage.TaskInsert{Project: "tasks", Title: "Original", Reporter: "user"}, apiActor())
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID
	response := taskRequest(h, http.MethodPatch, path, `{"status":"done","title":"Confirmed title","specification":"Confirmed plan"}`, apiActor())
	if response.Code != 409 {
		t.Fatalf("guided completion: %d %s", response.Code, response.Body)
	}
	detail, err := s.Task(context.Background(), "tasks", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Task.Title != "Original" || detail.Task.Details != nil || detail.Task.Status == "done" {
		t.Fatalf("preview escaped: %+v", detail.Task)
	}
	response = taskRequest(h, http.MethodPost, path+"/confirmation", `{"changeset":null}`, apiActor())
	if response.Code != 200 {
		t.Fatalf("confirmation: %d %s", response.Code, response.Body)
	}
	detail, err = s.Task(context.Background(), "tasks", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Task.Title != "Confirmed title" || detail.Task.Details == nil || *detail.Task.Details != "Confirmed plan" || detail.Task.Status != "done" {
		t.Fatalf("confirmation lost metadata: %+v", detail.Task)
	}
}

func TestGuidedTaskCompletionHTTP(t *testing.T) {
	_, h := taskAPI(t)
	actor := apiActor()
	created := taskRequest(h, "POST", "/v1/projects/tasks/tasks", `{"title":"Finish work","root_reason":"user-directed","specification":"Complete the feature"}`, actor)
	var task storage.Task
	if err := json.Unmarshal(created.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/tasks/" + task.ID
	question := taskRequest(h, "PATCH", path, `{"status":"done"}`, actor)
	if question.Code != 409 || !strings.Contains(question.Body.String(), "task has not moved") {
		t.Fatalf("question %d %s", question.Code, question.Body.String())
	}
	mutation := taskRequest(h, "POST", path+"/confirmation", `{"task_type":"software"}`, actor)
	if mutation.Code != 200 || !strings.Contains(mutation.Body.String(), "task_set_changeset") || !strings.Contains(mutation.Body.String(), "`id: "+task.ID+"`") || !strings.Contains(mutation.Body.String(), "`changeset: [every modified, added or deleted path]`") || strings.Contains(mutation.Body.String(), "amux set-changeset") {
		t.Fatalf("mutation confirmation %d %s", mutation.Code, mutation.Body.String())
	}
	done := taskRequest(h, "POST", path+"/confirmation", `{"changeset":["main.go"]}`, actor)
	if done.Code != 200 {
		t.Fatalf("completion %d %s", done.Code, done.Body.String())
	}
	if err := json.Unmarshal(done.Body.Bytes(), &task); err != nil || task.Status != "done" || len(task.Changeset) != 1 {
		t.Fatalf("done %+v, %v", task, err)
	}
	reviews := taskRequest(h, "GET", "/v1/projects/tasks/tasks?all_goals=true", "", nil)
	if reviews.Code != 200 || !strings.Contains(reviews.Body.String(), "Documentation review: Finish work") || !strings.Contains(reviews.Body.String(), "Review: Finish work") {
		t.Fatalf("review queue %d %s", reviews.Code, reviews.Body.String())
	}
}

func TestHTTPPeerCompletionAndParking(t *testing.T) {
	_, h := taskAPI(t)
	actor := apiActor()
	created := taskRequest(h, "POST", "/v1/projects/tasks/tasks", `{"title":"Parked work","root_reason":"user-directed","specification":"Await a decision"}`, actor)
	var task storage.Task
	json.Unmarshal(created.Body.Bytes(), &task)
	path := "/v1/projects/tasks/tasks/" + task.ID
	parked := taskRequest(h, "PATCH", path, `{"status":"user_review","review_action":"Approve the release","changeset":null}`, actor)
	if parked.Code != 200 {
		t.Fatalf("parking %d %s", parked.Code, parked.Body.String())
	}
	peer := *actor
	peer.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	peer.Provider = "claude"
	done := taskRequest(h, "PATCH", path, `{"status":"done","changeset":null}`, &peer)
	if done.Code != 200 {
		t.Fatalf("peer completion %d %s", done.Code, done.Body.String())
	}
	if err := json.Unmarshal(done.Body.Bytes(), &task); err != nil || task.OwnerOrigin == nil || *task.OwnerOrigin != *actor {
		t.Fatalf("implementer changed: %+v, %v", task, err)
	}
}

func TestTaskIssuesRouteListsDelegatedTasksWithoutARunner(t *testing.T) {
	tests := []struct {
		name      string
		delegated bool
		want      int
	}{
		{name: "delegated task in a project without runners", delegated: true, want: 1},
		{name: "no delegated task", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, h := taskAPI(t)
			ctx := context.Background()
			if err := store.InsertProject(ctx, storage.Project{Ident: "target", ChannelName: "none", Kind: "adhoc"}); err != nil {
				t.Fatal(err)
			}
			parent, err := store.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Parent", Reporter: "fixture"}, apiActor())
			if err != nil {
				t.Fatal(err)
			}
			if tt.delegated {
				if _, err := store.DelegateTask(ctx, storage.TaskDelegationInput{SourceProject: "tasks", TargetProject: "target", Title: "Build dependency", Reporter: "fixture", ParentID: &parent.ID}, apiActor()); err != nil {
					t.Fatal(err)
				}
			}
			res := taskRequest(h, "GET", "/v1/task-issues", "", nil)
			var issues []storage.ProjectIssues
			if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &issues) != nil || issues == nil || len(issues) != tt.want {
				t.Fatalf("task issues HTTP %d\n Recv: %s\n Want %d projects", res.Code, res.Body.String(), tt.want)
			}
			if tt.want == 1 && (issues[0].ProjectIdent != "target" || len(issues[0].Tasks) != 1 || issues[0].Tasks[0].SourceProjectIdent != "tasks" ||
				issues[0].Tasks[0].Reason != "No machine is running agents for this project" || issues[0].LastRunnerSeenAt != nil) {
				t.Errorf("task issues\n Recv: %#v\n Want target with one task from tasks", issues)
			}
		})
	}
}
