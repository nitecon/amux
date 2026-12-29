package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/schedule"
)

func TestReleaseWaitHTTP(t *testing.T) {
	s, handler := taskAPI(t)
	for _, tt := range []struct {
		body    string
		code    int
		pending bool
	}{
		{`{"pending":true}`, http.StatusOK, true},
		{`{}`, http.StatusBadRequest, true},
		{`{"pending":false}`, http.StatusOK, false},
	} {
		res := taskRequest(handler, http.MethodPut, "/v1/projects/tasks/release-wait", tt.body, nil)
		p, err := s.Project(t.Context(), "tasks")
		if err != nil {
			t.Fatal(err)
		}
		if res.Code != tt.code || p.ReleasePending != tt.pending {
			t.Fatalf("set release wait %s\n Recv: %d %t\n Want %d %t", tt.body, res.Code, p.ReleasePending, tt.code, tt.pending)
		}
	}
}

func TestTaskScheduleHTTPLifecycle(t *testing.T) {
	_, handler := taskAPI(t)
	base := "/v1/projects/tasks/schedules"
	decode := func(t *testing.T, body []byte, value any) {
		t.Helper()
		if err := json.Unmarshal(body, value); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
	}
	if res := taskRequest(handler, http.MethodGet, base, "", nil); res.Code != http.StatusOK || res.Body.String() != "[]\n" {
		t.Fatalf("empty list: %d %s", res.Code, res.Body)
	}
	definition := `{"name":"hourly-loop","cron":"0 * * * *","timezone":"America/New_York","title":"SRE hourly loop","specification":"Run one cycle.","labels":["os:linux"]}`
	res := taskRequest(handler, http.MethodPost, base, definition, nil)
	var created storage.TaskSchedule
	if res.Code != http.StatusOK {
		t.Fatalf("create: %d %s", res.Code, res.Body)
	}
	decode(t, res.Body.Bytes(), &created)
	if !created.Enabled || created.NextRunAt == nil || *created.NextRunAt <= time.Now().UnixMilli() || created.Timezone != "America/New_York" {
		t.Fatalf("created schedule: %+v", created)
	}
	if res := taskRequest(handler, http.MethodPost, base, definition, nil); res.Code != http.StatusConflict {
		t.Fatalf("duplicate: %d %s", res.Code, res.Body)
	}
	if res := taskRequest(handler, http.MethodPost, base, `{"name":"bad","cron":"every hour","title":"t","specification":"s"}`, nil); res.Code != http.StatusBadRequest {
		t.Fatalf("invalid cron: %d %s", res.Code, res.Body)
	}
	if res := taskRequest(handler, http.MethodPost, "/v1/projects/absent/schedules", definition, nil); res.Code != http.StatusNotFound {
		t.Fatalf("unknown project: %d %s", res.Code, res.Body)
	}

	res = taskRequest(handler, http.MethodPatch, base+"/hourly-loop", `{"enabled":false}`, nil)
	var paused storage.TaskSchedule
	if res.Code != http.StatusOK {
		t.Fatalf("pause: %d %s", res.Code, res.Body)
	}
	decode(t, res.Body.Bytes(), &paused)
	if paused.Enabled || paused.NextRunAt != nil {
		t.Fatalf("paused schedule: %+v", paused)
	}
	if res := taskRequest(handler, http.MethodPatch, base+"/hourly-loop", `{}`, nil); res.Code != http.StatusBadRequest {
		t.Fatalf("pause without enabled: %d %s", res.Code, res.Body)
	}
	if res := taskRequest(handler, http.MethodPatch, base+"/absent", `{"enabled":true}`, nil); res.Code != http.StatusNotFound {
		t.Fatalf("resume unknown: %d %s", res.Code, res.Body)
	}
	if res := taskRequest(handler, http.MethodGet, base+"/hourly-loop/runs?limit=5", "", nil); res.Code != http.StatusOK || res.Body.String() != "[]\n" {
		t.Fatalf("runs: %d %s", res.Code, res.Body)
	}
	if res := taskRequest(handler, http.MethodGet, base+"/hourly-loop/runs?limit=0", "", nil); res.Code != http.StatusBadRequest {
		t.Fatalf("runs with invalid limit: %d %s", res.Code, res.Body)
	}
	if res := taskRequest(handler, http.MethodDelete, base+"/hourly-loop", "", nil); res.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", res.Code, res.Body)
	}
	if res := taskRequest(handler, http.MethodDelete, base+"/hourly-loop", "", nil); res.Code != http.StatusNotFound {
		t.Fatalf("second delete: %d %s", res.Code, res.Body)
	}
}

// A server clock tick at the occurrence starts the saved task as ordinary
// queued work and publishes it to the task source that drives assignment.
func TestGatewayClockTickStartsDueTaskSchedule(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	store, _ := taskAPI(t)
	created := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	if _, err := schedule.Create(ctx, store, "tasks", storage.TaskScheduleInput{
		Name: "hourly-loop", Cron: "0 * * * *", Timezone: "UTC", Title: "SRE hourly loop", Specification: "Run one cycle.",
	}, created.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	router, err := NewGatewayFISM(store, 7, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !router.Registry().Subscribes("schedule", "clock.tick", 1) {
		t.Fatal("schedule controller is not subscribed to clock.tick")
	}
	if err := router.reconcileClock(ctx, created.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if runs, err := store.TaskScheduleRuns(ctx, "tasks", "hourly-loop", 10); err != nil || len(runs) != 0 {
		t.Fatalf("tick before the occurrence: %+v %v", runs, err)
	}
	if err := router.reconcileClock(ctx, created.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	runs, err := store.TaskScheduleRuns(ctx, "tasks", "hourly-loop", 10)
	if err != nil || len(runs) != 1 || runs[0].Outcome != storage.TaskScheduleStarted || runs[0].TaskID == nil {
		t.Fatalf("runs after the occurrence: %+v %v", runs, err)
	}
	task, err := store.Task(ctx, "tasks", *runs[0].TaskID)
	if err != nil || task.Task.Status != "todo" || task.Task.OwnerOrigin != nil {
		t.Fatalf("queued task: %+v %v", task, err)
	}
	changes, err := store.PendingTaskChanges(ctx, 10)
	if err != nil || len(changes) != 1 {
		t.Fatalf("task changes awaiting the task source: %+v %v", changes, err)
	}
}

func TestTaskScheduleHTTPUpdate(t *testing.T) {
	base := "/v1/projects/tasks/schedules"
	definition := `{"name":"hourly-loop","cron":"0 * * * *","title":"SRE hourly loop","specification":"Run one cycle.","labels":["os:linux"],"hostname":"alpha"}`
	saved := storage.TaskScheduleInput{Name: "hourly-loop", Cron: "0 * * * *", Timezone: "UTC", Title: "SRE hourly loop", Specification: "Run one cycle.", Labels: []string{"os:linux"}, Hostname: "alpha"}
	edited := func(edit func(*storage.TaskScheduleInput)) storage.TaskScheduleInput {
		input := saved
		edit(&input)
		return input
	}
	tests := []struct {
		name   string
		target string
		body   string
		status int
		want   storage.TaskScheduleInput
	}{
		{name: "specification only", body: `{"specification":"Run two cycles."}`, status: http.StatusOK,
			want: edited(func(input *storage.TaskScheduleInput) { input.Specification = "Run two cycles." })},
		{name: "every field", body: `{"cron":"30 6 * * *","timezone":"America/New_York","title":"Morning","specification":"Other.","labels":["os:windows"],"hostname":"beta"}`, status: http.StatusOK,
			want: storage.TaskScheduleInput{Name: "hourly-loop", Cron: "30 6 * * *", Timezone: "America/New_York", Title: "Morning", Specification: "Other.", Labels: []string{"os:windows"}, Hostname: "beta"}},
		{name: "empty hostname returns to any machine", body: `{"hostname":""}`, status: http.StatusOK,
			want: edited(func(input *storage.TaskScheduleInput) { input.Hostname = "" })},
		{name: "invalid cron", body: `{"cron":"every hour"}`, status: http.StatusBadRequest, want: saved},
		{name: "invalid timezone", body: `{"timezone":"Mars/Olympus"}`, status: http.StatusBadRequest, want: saved},
		{name: "invalid label", body: `{"labels":["os:plan9"]}`, status: http.StatusBadRequest, want: saved},
		{name: "null label", body: `{"labels":[null]}`, status: http.StatusBadRequest, want: saved},
		{name: "numeric label", body: `{"labels":[7]}`, status: http.StatusBadRequest, want: saved},
		{name: "cron that never occurs", body: `{"cron":"0 0 31 2 *"}`, status: http.StatusBadRequest, want: saved},
		{name: "empty title", body: `{"title":""}`, status: http.StatusBadRequest, want: saved},
		{name: "empty specification", body: `{"specification":" "}`, status: http.StatusBadRequest, want: saved},
		{name: "no fields", body: `{}`, status: http.StatusBadRequest, want: saved},
		{name: "name cannot change", body: `{"name":"other"}`, status: http.StatusBadRequest, want: saved},
		{name: "unknown schedule", target: "absent", body: `{"title":"Morning"}`, status: http.StatusNotFound, want: saved},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, handler := taskAPI(t)
			if res := taskRequest(handler, http.MethodPost, base, definition, nil); res.Code != http.StatusOK {
				t.Fatalf("create: %d %s", res.Code, res.Body)
			}
			target := "hourly-loop"
			if tt.target != "" {
				target = tt.target
			}
			res := taskRequest(handler, http.MethodPatch, base+"/"+target, tt.body, nil)
			var listed []storage.TaskSchedule
			list := taskRequest(handler, http.MethodGet, base, "", nil)
			if err := json.Unmarshal(list.Body.Bytes(), &listed); err != nil || len(listed) != 1 {
				t.Fatalf("list: %s %v", list.Body, err)
			}
			got := storage.TaskScheduleInput{Name: listed[0].Name, Cron: listed[0].Cron, Timezone: listed[0].Timezone, Title: listed[0].Title,
				Specification: listed[0].Specification, Labels: listed[0].Labels, Hostname: listed[0].Hostname}
			if res.Code != tt.status || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("PATCH %s\n Recv: %d %s, saved %+v\n Want %d, saved %+v", tt.body, res.Code, res.Body, got, tt.status, tt.want)
			}
		})
	}
}
