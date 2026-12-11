package gateway

import (
	"net/http"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/storage"
)

func (a *Gateway) integrationCandidates(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.IntegrationCandidates(r.Context(), r.PathValue("ident"))
	if err != nil {
		taskError(w, err)
		return
	}
	writeJSON(w, items)
}

func (a *Gateway) recordExternalIntegration(w http.ResponseWriter, r *http.Request) {
	actor, ok := requestActor(w, r)
	if !ok {
		return
	}
	if actor != nil || auth.BrowserUser(r.Context()) != nil {
		taskError(w, storage.ErrTaskOwnership)
		return
	}
	var report struct {
		storage.IntegrationCandidate
		Tip string `json:"tip"`
	}
	if !readTaskRequest(w, r, &report) {
		return
	}
	if report.TaskID != r.PathValue("id") {
		writeError(w, http.StatusBadRequest, "task identity mismatch")
		return
	}
	if err := a.store.RecordExternalIntegration(r.Context(), r.PathValue("ident"), report.IntegrationCandidate, report.Tip); err != nil {
		taskError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
