package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/nitecon/amux/memory"
)

func (a *Gateway) readGatewayMemory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := memory.ValidateRecordID(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	project, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	record, err := memory.ReadCurrent(r.Context(), a.store, project, id)
	if errors.Is(err, memory.ErrRecordNotFound) {
		writeError(w, http.StatusNotFound, "memory not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "memory read failed")
		return
	}
	a.writeMemoryRetrievalResponse(w, r, record, []memory.AccessRef{{Project: project, ID: id}})
}

func (a *Gateway) retrieveGatewayMemories(w http.ResponseWriter, r *http.Request) {
	var request memory.RetrievalRequest
	if !readMemoryRetrievalRequest(w, r, &request) {
		return
	}
	if err := memory.ValidateRetrievalRequest(request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	project, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	result, err := memory.HybridSearch(r.Context(), a.store, project, request)
	if err != nil {
		memoryRetrievalError(w, err)
		return
	}
	accesses := make([]memory.AccessRef, 0, len(result.Results))
	for _, item := range result.Results {
		accesses = append(accesses, memory.AccessRef{Project: item.Memory.ProjectIdent, ID: item.Memory.ID})
	}
	a.writeMemoryRetrievalResponse(w, r, result, accesses)
}

func (a *Gateway) writeMemoryRetrievalResponse(w http.ResponseWriter, r *http.Request, result any, accesses []memory.AccessRef) {
	body, err := json.Marshal(result)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "memory retrieval failed")
		return
	}
	// Match the gateway client's 5 MiB response bound without truncating results.
	if len(body) > 5<<20 {
		writeMemoryRetrievalError(w, http.StatusBadRequest, "memory_search_response_too_large", "memory search response exceeds the wire limit; reduce the result limit")
		return
	}
	if err := memory.RecordAccess(r.Context(), a.store, accesses); err != nil {
		writeError(w, http.StatusInternalServerError, "memory retrieval failed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (a *Gateway) rebuildGatewayMemorySearch(w http.ResponseWriter, r *http.Request) {
	var request struct{}
	if !readMemoryRetrievalRequest(w, r, &request) {
		return
	}
	project, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	result, err := memory.RebuildSearch(r.Context(), a.store, project)
	if err != nil {
		memoryRetrievalError(w, err)
		return
	}
	writeJSON(w, result)
}

func readMemoryRetrievalRequest(w http.ResponseWriter, r *http.Request, request any) bool {
	const maxBody = 512 << 10
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil || len(bytes.TrimSpace(body)) == 0 || bytes.TrimSpace(body)[0] != '{' {
		writeError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return readJSONRequest(w, r, request, maxBody)
}

func memoryRetrievalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, memory.ErrSearchRequest):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, memory.ErrSearchIndexIncomplete):
		writeMemoryRetrievalError(w, http.StatusServiceUnavailable, "memory_search_index_incomplete", memory.ErrSearchIndexIncomplete.Error())
	case errors.Is(err, memory.ErrSearchUnavailable):
		writeMemoryRetrievalError(w, http.StatusServiceUnavailable, "memory_search_unavailable", memory.ErrSearchUnavailable.Error())
	default:
		writeError(w, http.StatusInternalServerError, "memory retrieval failed")
	}
}

func writeMemoryRetrievalError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
}
