package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	server "github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestRequesterCreationKeepsExecutorIndependentAndChecksCapabilityBeforePost(t *testing.T) {
	actor := delegationTestActor()
	requester := storage.RegisteredTargetIdentity{Origin: actor, Generation: uuid.NewString()}
	executor := uuid.NewString()
	for _, scenario := range []string{"accepted", "missing capability", "unsupported capability", "missing acknowledgement"} {
		t.Run(scenario, func(t *testing.T) {
			var reads, writes atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == "/v1/tasks/capabilities" {
					reads.Add(1)
					if scenario == "missing capability" {
						fmt.Fprint(w, `{}`)
					} else if scenario == "unsupported capability" {
						fmt.Fprint(w, `{"requester_subscriptions":0}`)
					} else {
						fmt.Fprint(w, `{"requester_subscriptions":1}`)
					}
					return
				}
				writes.Add(1)
				if r.Method != "POST" || r.URL.Path != "/v1/projects/demo/tasks" || reads.Load() != 1 || r.Header.Get("X-Agent-Session-Id") != actor.SessionID {
					t.Errorf("wrong creation ordering/scope: %s %s", r.Method, r.URL.Path)
				}
				var body TaskCreateInput
				if json.NewDecoder(r.Body).Decode(&body) != nil || body.Requester == nil || *body.Requester != requester || body.Specification == nil || *body.Specification != "literal\ncontext" {
					t.Errorf("requester creation body changed: %+v", body)
				}
				accepted := map[string]any{"id": uuid.NewString(), "project_ident": "demo", "status": "todo", "parent": nil, "owner_agent_id": executor, "requester": requester}
				if scenario == "missing acknowledgement" {
					delete(accepted, "requester")
				}
				json.NewEncoder(w).Encode(accepted)
			}))
			defer host.Close()
			client, _ := New(host.URL, "fixture-key", host.Client())
			literal := "literal\ncontext"
			raw, err := client.TaskCreate(context.Background(), "demo", TaskCreateInput{Title: "Review", Specification: &literal, Requester: &requester}, &actor, nil)
			if scenario == "accepted" {
				if err != nil {
					t.Fatal(err)
				}
				var task storage.Task
				if json.Unmarshal(raw, &task) != nil || task.OwnerAgentID == nil || *task.OwnerAgentID != executor {
					t.Fatalf("subscription replaced executor: %s", raw)
				}
			} else if err == nil {
				t.Fatal("unconfirmed subscription accepted")
			}
			wantWrites := int32(1)
			if scenario == "missing capability" || scenario == "unsupported capability" {
				wantWrites = 0
			}
			if reads.Load() != 1 || writes.Load() != wantWrites {
				t.Fatalf("unexpected mutation/retry: reads=%d writes=%d", reads.Load(), writes.Load())
			}
			if scenario == "missing acknowledgement" && !strings.Contains(err.Error(), "inspect the task before retrying") {
				t.Fatalf("missing uncertainty guidance: %v", err)
			}
		})
	}
}

func TestHumanRequesterSetClearRequireExactResourceAndDoNotImpersonateWatcher(t *testing.T) {
	watcher := storage.RegisteredTargetIdentity{Origin: delegationTestActor(), Generation: uuid.NewString()}
	id := uuid.NewString()
	for _, scenario := range []string{"set", "clear", "wrong project", "wrong task", "wrong requester", "missing requester", "clear missing requester"} {
		t.Run(scenario, func(t *testing.T) {
			var reads, writes atomic.Int32
			var requested *storage.RegisteredTargetIdentity
			if scenario != "clear" && scenario != "clear missing requester" {
				requested = &watcher
			}
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == "/v1/tasks/capabilities" {
					reads.Add(1)
					fmt.Fprint(w, `{"requester_subscriptions":1}`)
					return
				}
				writes.Add(1)
				if r.Method != "PUT" || r.URL.Path != taskPath("demo")+"/"+id+"/requester" {
					t.Errorf("wrong requester resource: %s %s", r.Method, r.URL.Path)
				}
				for key := range r.Header {
					if strings.HasPrefix(strings.ToLower(key), "x-agent-") {
						t.Errorf("human impersonated watcher through %s", key)
					}
				}
				var body map[string]json.RawMessage
				if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 {
					t.Errorf("requester setter body invalid: %+v", body)
				}
				value, present := body["requester"]
				var actual *storage.RegisteredTargetIdentity
				if !present || json.Unmarshal(value, &actual) != nil || (requested == nil && actual != nil) || (requested != nil && (actual == nil || *actual != *requested)) {
					t.Error("requester field omitted or changed in request")
				}
				accepted := map[string]any{"id": id, "project_ident": "demo", "status": "todo", "requester": requested}
				switch scenario {
				case "wrong project":
					accepted["project_ident"] = "other"
				case "wrong task":
					accepted["id"] = uuid.NewString()
				case "wrong requester":
					accepted["requester"] = nil
				case "missing requester", "clear missing requester":
					delete(accepted, "requester")
				}
				json.NewEncoder(w).Encode(accepted)
			}))
			defer host.Close()
			client, _ := New(host.URL, "fixture-key", host.Client())
			_, err := client.SetTaskRequester(context.Background(), "demo", id, requested, nil)
			if scenario == "set" || scenario == "clear" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "inspect") {
				t.Fatalf("unconfirmed requester accepted: %v", err)
			}
			if reads.Load() != 1 || writes.Load() != 1 {
				t.Fatalf("setter retried: reads=%d writes=%d", reads.Load(), writes.Load())
			}
		})
	}
}

func TestRequesterTargetResolvesOnlyUniqueCurrentExactExecution(t *testing.T) {
	actor := delegationTestActor()
	now := time.Now().UnixMilli()
	want := storage.RegisteredTargetIdentity{Origin: actor, Generation: uuid.NewString()}
	entry := func(target storage.RegisteredTargetIdentity) storage.RegisteredTarget {
		return storage.RegisteredTarget{Target: target, SeenAt: now - 1000, ExpiresAt: now + 119000}
	}
	for _, scenario := range []string{"exact", "duplicate", "expired", "same session foreign instance", "no advertisement", "nil generation"} {
		t.Run(scenario, func(t *testing.T) {
			targets := []storage.RegisteredTarget{entry(want)}
			switch scenario {
			case "duplicate":
				targets = append(targets, entry(want))
			case "expired":
				targets[0].SeenAt = now - 121000
				targets[0].ExpiresAt = now - 1000
			case "same session foreign instance":
				targets[0].Target.Origin.InstanceID = uuid.NewString()
			case "no advertisement":
				targets = nil
			case "nil generation":
				targets[0].Target.Generation = uuid.Nil.String()
			}
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != taskTargetsPath("demo") {
					t.Errorf("discovery mutated: %s %s", r.Method, r.URL.Path)
				}
				json.NewEncoder(w).Encode(storage.TargetDirectory{Targets: targets})
			}))
			defer host.Close()
			client, _ := New(host.URL, "fixture-key", host.Client())
			got, err := client.RequesterTarget(context.Background(), "demo", actor)
			if scenario == "exact" {
				if err != nil || got == nil || *got != want {
					t.Fatalf("exact requester=%+v err=%v", got, err)
				}
			} else if err == nil {
				t.Fatalf("ambiguous/unavailable requester accepted: %+v", got)
			}
		})
	}
}

func TestInvalidRequesterMutationSendsNoRequests(t *testing.T) {
	var requests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer host.Close()
	client, _ := New(host.URL, "fixture-key", host.Client())
	actor := delegationTestActor()
	for _, target := range []storage.RegisteredTargetIdentity{{Origin: actor, Generation: uuid.Nil.String()}, {Origin: actor, Generation: "bad"}, {Origin: delegationTestActor(), Generation: uuid.NewString()}} {
		if _, err := client.SetTaskRequester(context.Background(), "demo", uuid.NewString(), &target, &actor); err == nil {
			t.Fatal("invalid setter accepted")
		}
		if _, err := client.TaskCreate(context.Background(), "demo", TaskCreateInput{Title: "Review", Requester: &target}, &actor, nil); err == nil {
			t.Fatal("invalid creation accepted")
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid requester reached gateway %d times", requests.Load())
	}
}

func requesterClientFixture(t *testing.T) (*storage.Store, http.Handler, *storage.Task, agent.Origin) {
	t.Helper()
	ctx := context.Background()
	s, err := openGatewayClientFixture(ctx, filepath.Join(t.TempDir(), "requesters.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, project := range []string{"source", "target"} {
		if err := s.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	actor := delegationTestActor()
	parent, err := s.InsertTask(ctx, storage.TaskInsert{Project: "source", Title: "Parent", Reporter: actor.SessionID}, &actor)
	if err != nil {
		t.Fatal(err)
	}
	api, err := server.NewHandler(s, "requester-fixture")
	if err != nil {
		t.Fatal(err)
	}
	return s, api, parent, actor
}

func TestRequesterClientRoundTripAndDelegationCapabilityInteroperate(t *testing.T) {
	s, api, parent, actor := requesterClientFixture(t)
	ctx := context.Background()
	host := httptest.NewServer(api)
	defer host.Close()
	client, _ := New(host.URL, "requester-fixture", host.Client())
	registered, err := client.RegisterTarget(ctx, "source", storage.TargetRegistration{Origin: actor, Generation: actor.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	self, err := client.RequesterTarget(ctx, "source", actor)
	if err != nil || self == nil || *self != registered.Target {
		t.Fatalf("self=%+v err=%v", self, err)
	}
	raw, err := client.TaskCreate(ctx, "source", TaskCreateInput{Title: "Requested work", ParentID: &parent.ID, Requester: self}, &actor, nil)
	if err != nil {
		t.Fatal(err)
	}
	var task storage.Task
	if json.Unmarshal(raw, &task) != nil {
		t.Fatalf("invalid created task %s", raw)
	}
	watcher := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "linux"}
	watcherRegistration, err := client.RegisterTarget(ctx, "source", storage.TargetRegistration{Origin: watcher, Generation: watcher.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := client.SetTaskRequester(ctx, "source", task.ID, &watcherRegistration.Target, nil)
	if err != nil || updated.OwnerOrigin == nil || *updated.OwnerOrigin != actor || updated.Status != "todo" {
		t.Fatalf("human selected watcher changed work: %+v %v", updated, err)
	}
	cleared, err := client.SetTaskRequester(ctx, "source", task.ID, nil, &watcher)
	if err != nil || string(cleared.Requester) != "null" || cleared.OwnerOrigin == nil || *cleared.OwnerOrigin != actor {
		t.Fatalf("requester could not clear independently: %+v %v", cleared, err)
	}
	input := TaskDelegateInput{TargetProject: "target", Title: "Cross-project handoff", ParentID: &parent.ID, Requester: self}
	delegated, err := client.DelegateTask(ctx, "source", input, &actor, nil)
	if err != nil {
		t.Fatal(err)
	}
	var acknowledged storage.RegisteredTargetIdentity
	if json.Unmarshal(delegated.SourceTask.Requester, &acknowledged) != nil || acknowledged != *self || string(delegated.TargetTask.Requester) != "null" || delegated.TargetTask.OwnerOrigin != nil {
		t.Fatalf("delegation requester/executor scopes changed: %+v", delegated)
	}
	if _, err := client.TaskUpdate(ctx, "target", delegated.TargetTask.ID, storage.TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage("null")}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := client.TaskUpdate(ctx, "source", delegated.SourceTask.ID, storage.TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage("null")}, &actor, nil); err != nil {
		t.Fatal(err)
	}
	detail, err := s.Task(ctx, "target", delegated.TargetTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	confirmed := false
	for _, comment := range detail.Comments {
		confirmed = confirmed || strings.Contains(comment.Content, "confirmed completion")
	}
	if !confirmed {
		t.Fatal("source acceptance did not confirm target completion")
	}
}

func TestRequesterSetterDoesNotReplayAfterCommittedConnectionLoss(t *testing.T) {
	s, api, parent, actor := requesterClientFixture(t)
	ctx := context.Background()
	var puts atomic.Int32
	var capabilityRemote, mutationRemote atomic.Value
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/tasks/capabilities" {
			capabilityRemote.Store(r.RemoteAddr)
		}
		if r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/requester") {
			api.ServeHTTP(w, r)
			return
		}
		puts.Add(1)
		mutationRemote.Store(r.RemoteAddr)
		result := httptest.NewRecorder()
		api.ServeHTTP(result, r)
		if result.Code != http.StatusOK {
			w.WriteHeader(result.Code)
			w.Write(result.Body.Bytes())
			return
		}
		connection, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack committed requester response: %v", err)
			return
		}
		connection.Close()
	}))
	defer host.Close()
	client, _ := New(host.URL, "requester-fixture", host.Client())
	registered, err := client.RegisterTarget(ctx, "source", storage.TargetRegistration{Origin: actor, Generation: actor.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.SetTaskRequester(ctx, "source", parent.ID, &registered.Target, &actor)
	if result != nil || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("lost acknowledgement=%+v %v", result, err)
	}
	if puts.Load() != 1 {
		t.Fatalf("committed requester setter replayed %d times", puts.Load())
	}
	if capabilityRemote.Load() == nil || capabilityRemote.Load() != mutationRemote.Load() {
		t.Fatal("fixture did not exercise a reused connection")
	}
	detail, err := s.Task(ctx, "source", parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	var persisted storage.RegisteredTargetIdentity
	if json.Unmarshal(detail.Task.Requester, &persisted) != nil || persisted != registered.Target {
		t.Fatal("requester mutation did not commit before acknowledgement loss")
	}
}

func TestRequesterToolsRequireCapabilityAndExactSelfAcknowledgement(t *testing.T) {
	for _, name := range []string{"task_create", "task_delegate", "task_set_requester"} {
		for _, scenario := range []string{"accepted", "missing capability", "missing acknowledgement"} {
			t.Run(name+"/"+scenario, func(t *testing.T) {
				actor := delegationTestActor()
				id := uuid.NewString()
				conversationID := uuid.NewString()
				target := storage.RegisteredTargetIdentity{Origin: actor, Generation: uuid.NewString()}
				var caps, targets, writes atomic.Int32
				host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == "GET" && r.URL.Path == "/v1/tasks/capabilities" {
						caps.Add(1)
						if scenario == "missing capability" {
							fmt.Fprint(w, `{}`)
						} else {
							fmt.Fprint(w, `{"requester_subscriptions":1}`)
						}
						return
					}
					if r.Method == "GET" && r.URL.Path == taskTargetsPath("demo") {
						targets.Add(1)
						now := time.Now().UnixMilli()
						json.NewEncoder(w).Encode(storage.TargetDirectory{Targets: []storage.RegisteredTarget{{Target: target, SeenAt: now, ExpiresAt: now + 120000}}})
						return
					}
					writes.Add(1)
					if r.Method != "POST" || r.URL.Path != conversationPath("demo", conversationID)+"/tools" || r.Header.Get("X-Agent-Instance-Id") != actor.InstanceID {
						t.Errorf("wrong tool request %s %s", r.Method, r.URL.Path)
					}
					var receipt any
					if name == "task_delegate" {
						v := delegationTestReceipt()
						if scenario != "missing acknowledgement" {
							v["source_task"].(map[string]any)["requester"] = target
						}
						receipt = v
					} else {
						v := map[string]any{"id": id, "project_ident": "demo", "status": "todo", "requester": target}
						if scenario == "missing acknowledgement" {
							delete(v, "requester")
						}
						receipt = v
					}
					encoded, _ := json.Marshal(receipt)
					json.NewEncoder(w).Encode(storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: string(encoded)}}})
				}))
				defer host.Close()
				client, _ := New(host.URL, "fixture-key", host.Client())
				args := map[string]any{"title": "Review", "parent": delegationParent, "notify_results": true}
				if name == "task_delegate" {
					args["target_project"] = "other"
				}
				if name == "task_set_requester" {
					args = map[string]any{"id": id}
				}
				raw, _ := json.Marshal(args)
				_, err := client.CallTaskTool(context.Background(), "demo", conversationID, actor, name, raw)
				if scenario == "accepted" {
					if err != nil {
						t.Fatal(err)
					}
				} else if err == nil {
					t.Fatal("unconfirmed requester accepted")
				}
				if scenario == "missing acknowledgement" && !strings.Contains(err.Error(), "inspect") {
					t.Fatalf("missing uncertainty guidance %v", err)
				}
				wantWrites, wantTargets := int32(1), int32(1)
				if scenario == "missing capability" {
					wantWrites = 0
					wantTargets = 0
				}
				if caps.Load() != 1 || writes.Load() != wantWrites || targets.Load() != wantTargets {
					t.Fatalf("unexpected effects/retries: caps=%d targets=%d writes=%d", caps.Load(), targets.Load(), writes.Load())
				}
			})
		}
	}
}

func TestRequesterToolClearRequiresExplicitNullWithoutDiscovery(t *testing.T) {
	actor := delegationTestActor()
	id := uuid.NewString()
	conversationID := uuid.NewString()
	for _, acknowledged := range []bool{true, false} {
		t.Run(fmt.Sprint(acknowledged), func(t *testing.T) {
			var writes atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == "/v1/tasks/capabilities" {
					fmt.Fprint(w, `{"requester_subscriptions":1}`)
					return
				}
				if r.Method != "POST" {
					t.Errorf("clear unexpectedly discovers requester: %s", r.URL.Path)
					w.WriteHeader(500)
					return
				}
				writes.Add(1)
				receipt := map[string]any{"id": id, "project_ident": "demo", "status": "done"}
				if acknowledged {
					receipt["requester"] = nil
				}
				raw, _ := json.Marshal(receipt)
				json.NewEncoder(w).Encode(storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: string(raw)}}})
			}))
			defer host.Close()
			client, _ := New(host.URL, "fixture-key", host.Client())
			args, _ := json.Marshal(map[string]any{"id": id, "clear": true})
			_, err := client.CallTaskTool(context.Background(), "demo", conversationID, actor, "task_set_requester", args)
			if (err == nil) != acknowledged || writes.Load() != 1 {
				t.Fatalf("clear ack=%t err=%v writes=%d", acknowledged, err, writes.Load())
			}
		})
	}
}
