package gateway

import (
	"errors"
	"net/http"

	"github.com/nitecon/amux/memory"
)

func (a *Gateway) importCurrentMemories(w http.ResponseWriter, r *http.Request) {
	var request memory.ImportCurrentRequest
	if !readJSONRequest(w, r, &request, 2<<20) {
		return
	}
	project, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	if r, request.Source, ok = a.memoryCaller(w, r); !ok {
		return
	}
	response, err := memory.ImportCurrent(r.Context(), a.store, project, request)
	if err != nil {
		if memoryCallerRejected(w, err) {
			return
		}
		if errors.Is(err, memory.ErrImportRequest) {
			writeError(w, http.StatusBadRequest, "invalid memory import request")
		} else {
			writeError(w, http.StatusInternalServerError, "memory import failed")
		}
		return
	}
	writeJSON(w, response)
}
