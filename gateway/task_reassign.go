package gateway

import (
	"net/http"
	"strings"
	"time"

	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
)

func (a *Gateway) taskProviderStartFailed(w http.ResponseWriter, r *http.Request) {
	actor, ok := requestActor(w, r)
	if !ok {
		return
	}
	if actor == nil {
		writeError(w, http.StatusBadRequest, "exact calling agent origin required")
		return
	}
	var request struct {
		Reason string `json:"reason"`
	}
	if !readTaskRequest(w, r, &request) {
		return
	}
	if err := a.store.FailTaskProviderStart(r.Context(), r.PathValue("ident"), r.PathValue("id"), *actor, request.Reason, time.Now().UTC()); err != nil {
		taskError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Gateway) taskCheckoutBlock(w http.ResponseWriter, r *http.Request) {
	actor, ok := requestActor(w, r)
	if !ok {
		return
	}
	if actor == nil {
		writeError(w, http.StatusBadRequest, "checkout block requires an exact execution")
		return
	}
	var request struct {
		Reason string `json:"reason"`
	}
	if !readTaskRequest(w, r, &request) {
		return
	}
	if err := a.store.SetTaskCheckoutBlock(r.Context(), r.PathValue("ident"), r.PathValue("id"), *actor, request.Reason); err != nil {
		taskError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Gateway) reassignTask(w http.ResponseWriter, r *http.Request) {
	actor, ok := requestActor(w, r)
	if !ok {
		return
	}
	if actor == nil {
		writeError(w, http.StatusBadRequest, "exact calling agent origin required")
		return
	}
	a.assignTaskHTTP(w, r, actor)
}

func (a *Gateway) assignTask(w http.ResponseWriter, r *http.Request) {
	origin, err := agentOrigin(r.Header)
	if err != nil || origin != nil {
		writeError(w, http.StatusBadRequest, "human assignment must not send agent identity headers")
		return
	}
	if id := strings.TrimSpace(r.Header.Get("X-Agent-Id")); id != "" && id != "_default" {
		writeError(w, http.StatusBadRequest, "human assignment must not send agent identity headers")
		return
	}
	a.assignTaskHTTP(w, r, nil)
}

func (a *Gateway) assignTaskHTTP(w http.ResponseWriter, r *http.Request, actor *agent.Origin) {
	var request *struct {
		Target *storage.RegisteredTargetIdentity `json:"target"`
		Proof  *storage.TaskHandoffProof         `json:"proof,omitempty"`
	}
	if !readTaskRequest(w, r, &request) {
		return
	}
	if request == nil || request.Target == nil {
		writeError(w, http.StatusBadRequest, "target is required")
		return
	}
	if _, err := agent.NormalizeOrigin(&request.Target.Origin); err != nil {
		writeError(w, http.StatusBadRequest, "target requires a complete execution origin")
		return
	}
	var task *storage.Task
	var err error
	if actor != nil {
		if request.Proof == nil {
			taskError(w, storage.ErrTaskConflict)
			return
		}
		task, err = a.store.HandoffTask(r.Context(), r.PathValue("ident"), r.PathValue("id"), *actor, *request.Target, *request.Proof, time.Now().UTC())
	} else {
		task, err = a.store.AssignTaskFromUser(r.Context(), r.PathValue("ident"), r.PathValue("id"), *request.Target, time.Now().UTC())
	}
	if err != nil {
		taskError(w, err)
		return
	}
	if task == nil {
		taskError(w, storage.ErrTaskNotFound)
		return
	}
	writeJSON(w, task)
}
