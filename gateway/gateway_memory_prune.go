package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/nitecon/amux/memory"
)

func (a *Gateway) pruneGatewayMemories(w http.ResponseWriter, r *http.Request) {
	var req memory.PruneRequest
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var extra any
	if dec.Decode(&req) != nil || dec.Decode(&extra) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid memory prune request")
		return
	}
	project, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	if r, _, ok = a.memoryCaller(w, r); !ok {
		return
	}
	result, err := memory.Prune(r.Context(), a.store, project, req)
	if err != nil {
		if memoryCallerRejected(w, err) {
			return
		}
		if errors.Is(err, memory.ErrPruneRequest) {
			writeError(w, http.StatusBadRequest, err.Error())
		} else {
			writeError(w, http.StatusInternalServerError, "memory prune failed")
		}
		return
	}
	writeJSON(w, result)
}
