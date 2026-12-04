package gateway

import (
	"errors"
	"net/http"

	"github.com/nitecon/amux/storage"
)

func (a *Gateway) pendingTaskBranchRetirements(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.PendingTaskBranchRetirements(r.Context(), r.PathValue("ident"))
	if err != nil {
		taskError(w, err)
		return
	}
	writeJSON(w, items)
}

func (a *Gateway) taskBranchRetirement(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Branch         string `json:"branch"`
		ExpectedCommit string `json:"expected_commit"`
		Deleted        *bool  `json:"deleted"`
	}
	if !readTaskRequest(w, r, &request) {
		return
	}
	project, id := r.PathValue("ident"), r.PathValue("id")
	if request.Deleted == nil {
		item, err := a.store.BeginTaskBranchRetirement(r.Context(), project, id, request.Branch, request.ExpectedCommit, nil)
		if err != nil {
			taskRetirementError(w, err)
			return
		}
		writeJSON(w, item)
		return
	}
	if err := a.store.FinishTaskBranchRetirement(r.Context(), project, id, request.Branch, request.ExpectedCommit, *request.Deleted, nil); err != nil {
		taskRetirementError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func taskRetirementError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrTaskBranchRetiring), errors.Is(err, storage.ErrTaskBranchRetired), errors.Is(err, storage.ErrTaskBranchRetirementConflict):
		writeError(w, http.StatusConflict, err.Error())
	default:
		taskError(w, err)
	}
}
