package gateway

import (
	"errors"
	"net/http"
	"time"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

type targetRegistrationRequest struct {
	Slot            *int    `json:"slot,omitempty"`
	Chat            bool    `json:"chat,omitempty"`
	Generation      string  `json:"generation"`
	CanonicalRemote *string `json:"canonical_remote"`
	DisplayName     *string `json:"display_name"`
	Hostname        *string `json:"hostname"`
}

type targetListEntry struct {
	Agent       *agent.Registered                `json:"agent,omitempty"`
	Target      storage.RegisteredTargetIdentity `json:"target"`
	SeenAt      int64                            `json:"seen_at"`
	ExpiresAt   int64                            `json:"expires_at"`
	DisplayName *string                          `json:"display_name"`
	Hostname    *string                          `json:"hostname"`
}

func targetRegistrationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrAgentSessionRetired):
		w.WriteHeader(http.StatusConflict)
		writeJSON(w, map[string]string{"code": "agent_session_retired", "error": "worker session has been superseded"})
	case errors.Is(err, storage.ErrAgentInstanceRetired):
		w.WriteHeader(http.StatusConflict)
		writeJSON(w, map[string]string{"code": "agent_instance_retired", "error": "worker execution has been superseded"})
	case errors.Is(err, storage.ErrTargetInput):
		writeError(w, http.StatusBadRequest, "invalid target registration")
	case errors.Is(err, storage.ErrTargetBinding):
		writeError(w, http.StatusConflict, "target binding does not match project")
	case errors.Is(err, storage.ErrTaskNotFound):
		writeError(w, http.StatusNotFound, "project not found")
	default:
		writeError(w, http.StatusInternalServerError, "target registration operation failed")
	}
}

func (a *Gateway) registerTargetRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/projects/{ident}/task-targets", func(w http.ResponseWriter, r *http.Request) {
		origin, err := agentOrigin(r.Header)
		if err != nil || origin == nil {
			writeError(w, http.StatusBadRequest, "native agent origin required")
			return
		}
		var request *targetRegistrationRequest
		if !readTaskRequest(w, r, &request) {
			return
		}
		if request == nil {
			writeError(w, http.StatusBadRequest, "target registration is required")
			return
		}
		registered, err := a.store.RegisterTarget(r.Context(), r.PathValue("ident"), storage.TargetRegistration{
			Origin:          *origin,
			Generation:      request.Generation,
			CanonicalRemote: request.CanonicalRemote,
			DisplayName:     request.DisplayName,
			Hostname:        request.Hostname,
			Slot:            request.Slot,
			Chat:            request.Chat,
		}, time.Now().UTC())
		if err != nil {
			targetRegistrationError(w, err)
			return
		}
		writeJSON(w, registered)
	})
	mux.HandleFunc("GET /v1/projects/{ident}/task-targets", func(w http.ResponseWriter, r *http.Request) {
		directory, err := a.store.TargetDirectory(r.Context(), r.PathValue("ident"), time.Now().UTC())
		if err != nil {
			targetRegistrationError(w, err)
			return
		}
		entries := make([]targetListEntry, len(directory.Targets))
		for i, target := range directory.Targets {
			entries[i] = targetListEntry{
				Agent:  target.Agent,
				Target: target.Target, SeenAt: target.SeenAt, ExpiresAt: target.ExpiresAt,
				DisplayName: target.DisplayName, Hostname: target.Hostname,
			}
		}
		writeJSON(w, struct {
			Targets         []targetListEntry             `json:"targets"`
			Machines        []storage.TaskMachineCapacity `json:"machines"`
			CanonicalRemote *string                       `json:"canonical_remote"`
		}{Targets: entries, Machines: directory.Machines, CanonicalRemote: directory.CanonicalRemote})
	})
}
