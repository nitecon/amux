package gateway

import (
	"errors"
	"net/http"

	"github.com/nitecon/amux/storage"
)

func (a *Gateway) observeLargeRepository(w http.ResponseWriter, r *http.Request) {
	if origin, err := agentOrigin(r.Header); err != nil || origin == nil {
		writeError(w, http.StatusBadRequest, "checkout observer requires an agent")
		return
	}
	var request struct {
		Repository string `json:"repository"`
	}
	if !readTaskRequest(w, r, &request) {
		return
	}
	if err := a.store.ObserveLargeRepository(r.Context(), r.PathValue("ident"), request.Repository); err != nil {
		if errors.Is(err, storage.ErrTargetBinding) {
			writeError(w, http.StatusConflict, "observed repository does not match project")
			return
		}
		taskError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Gateway) taskCheckoutBinding(w http.ResponseWriter, r *http.Request) {
	project, id := r.PathValue("ident"), r.PathValue("id")
	if r.Method == http.MethodGet {
		b, err := a.store.TaskCheckoutBinding(r.Context(), project, id)
		if err != nil {
			taskError(w, err)
			return
		}
		writeJSON(w, b)
		return
	}
	actor, ok := requestActor(w, r)
	if !ok {
		return
	}
	var req storage.TaskCheckoutBinding
	if !readTaskRequest(w, r, &req) {
		return
	}
	b, err := a.store.BindTaskCheckout(r.Context(), project, id, req, actor)
	if err != nil {
		if errors.Is(err, storage.ErrTaskCheckoutPrerequisite) || errors.Is(err, storage.ErrTaskBranchRetiring) {
			writeError(w, http.StatusFailedDependency, err.Error())
			return
		}
		if errors.Is(err, storage.ErrTaskCheckoutEvidence) {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		taskError(w, err)
		return
	}
	writeJSON(w, b)
}
