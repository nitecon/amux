package gateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/schedule"
	"github.com/rs/zerolog/log"
)

func (a *Gateway) registerTaskScheduleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("PUT /v1/projects/{ident}/release-wait", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Pending *bool `json:"pending"`
		}
		if !readTaskRequest(w, r, &request) {
			return
		}
		if request.Pending == nil {
			writeError(w, http.StatusBadRequest, "pending is required")
			return
		}
		if err := a.store.SetReleasePending(r.Context(), r.PathValue("ident"), *request.Pending); err != nil {
			taskError(w, err)
			return
		}
		writeJSON(w, request)
	})
	mux.HandleFunc("GET /v1/projects/{ident}/schedules", a.listTaskSchedules)
	mux.HandleFunc("POST /v1/projects/{ident}/schedules", a.createTaskSchedule)
	mux.HandleFunc("PATCH /v1/projects/{ident}/schedules/{name}", a.updateTaskSchedule)
	mux.HandleFunc("DELETE /v1/projects/{ident}/schedules/{name}", a.deleteTaskSchedule)
	mux.HandleFunc("GET /v1/projects/{ident}/schedules/{name}/runs", a.listTaskScheduleRuns)
}

func taskScheduleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrTaskScheduleInput):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, storage.ErrTaskScheduleNotFound):
		writeError(w, http.StatusNotFound, "project or task schedule not found")
	case errors.Is(err, storage.ErrTaskScheduleExists):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "task schedule operation failed")
	}
}

func (a *Gateway) listTaskSchedules(w http.ResponseWriter, r *http.Request) {
	schedules, err := a.store.TaskSchedules(r.Context(), r.PathValue("ident"))
	if err != nil {
		taskScheduleError(w, err)
		return
	}
	writeJSON(w, schedules)
}

func (a *Gateway) createTaskSchedule(w http.ResponseWriter, r *http.Request) {
	var input storage.TaskScheduleInput
	if !readTaskRequest(w, r, &input) {
		return
	}
	schedule, err := schedule.Create(r.Context(), a.store, r.PathValue("ident"), input, time.Now().UnixMilli())
	if err != nil {
		taskScheduleError(w, err)
		return
	}
	writeJSON(w, schedule)
}

func (a *Gateway) updateTaskSchedule(w http.ResponseWriter, r *http.Request) {
	var update storage.TaskScheduleUpdate
	if !readTaskRequest(w, r, &update) {
		return
	}
	if update == (storage.TaskScheduleUpdate{}) {
		writeError(w, http.StatusBadRequest, "supply at least one of cron, timezone, title, specification, labels, hostname or enabled")
		return
	}
	schedule, err := schedule.Update(r.Context(), a.store, r.PathValue("ident"), r.PathValue("name"), update, time.Now().UnixMilli())
	if err != nil {
		taskScheduleError(w, err)
		return
	}
	writeJSON(w, schedule)
}

func (a *Gateway) deleteTaskSchedule(w http.ResponseWriter, r *http.Request) {
	if err := a.store.DeleteTaskSchedule(r.Context(), r.PathValue("ident"), r.PathValue("name")); err != nil {
		taskScheduleError(w, err)
		return
	}
	writeJSON(w, map[string]bool{"deleted": true})
}

func (a *Gateway) listTaskScheduleRuns(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "limit must be a number")
			return
		}
		limit = parsed
	}
	runs, err := schedule.Runs(r.Context(), a.store, r.PathValue("ident"), r.PathValue("name"), limit)
	if err != nil {
		taskScheduleError(w, err)
		return
	}
	writeJSON(w, runs)
}

// reconcileTaskSchedules settles due schedules and logs each occurrence so the
// server log shows every start, skip, miss, and failure.
func reconcileTaskSchedules(store *storage.Store) func(context.Context, int64) error {
	return func(ctx context.Context, nowMS int64) error {
		runs, err := schedule.Reconcile(ctx, store, nowMS)
		for _, run := range runs {
			entry := log.Info()
			if run.Outcome != storage.TaskScheduleStarted {
				entry = log.Warn()
			}
			entry = entry.Ctx(ctx).Str("project", run.ProjectIdent).Str("schedule", run.Name).
				Time("scheduled_for", time.UnixMilli(run.ScheduledFor).UTC()).Str("outcome", run.Outcome)
			if run.TaskID != nil {
				entry = entry.Str("task_id", *run.TaskID)
			}
			if run.Detail != nil {
				entry = entry.Str("detail", *run.Detail)
			}
			entry.Msg("task schedule occurrence settled")
		}
		return errors.Join(err, store.CreateReadyReleaseTasks(ctx, "Prepare and publish a new release", releaseSpecification))
	}
}

const releaseSpecification = `Follow this repository's documented release requirements. Verify that checks on the release commit pass, apply any required version and changelog updates, publish the release, and verify the expected artifacts. If the repository has no release instructions, inspect its existing tags, choose the next appropriate semantic version (vMAJOR.MINOR.PATCH), create a new tag on the verified release commit, push the tag, and verify it on the remote. Preserve existing tags.`
