package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
)

func (a *Gateway) registerGatewayMemoryCopyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/projects/{ident}/memories/copy", a.copyGatewayMemory)
}
func (a *Gateway) copyGatewayMemory(w http.ResponseWriter, r *http.Request) {
	var req memory.CopyRequest
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var extra any
	if dec.Decode(&req) != nil || dec.Decode(&extra) != io.EOF || req.TargetProject == "" || req.TargetProject != projectid.NormalizeIdent(req.TargetProject) {
		writeError(w, http.StatusBadRequest, "invalid memory copy request")
		return
	}
	raw := r.PathValue("ident")
	if raw == "" || raw != projectid.NormalizeIdent(raw) {
		writeError(w, http.StatusBadRequest, "invalid source project")
		return
	}
	source, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	target, found, err := memory.ResolveProject(r.Context(), a.store, req.TargetProject)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "memory project lookup failed")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "destination project not found")
		return
	}
	req.TargetProject = target
	if r, req.Source, ok = a.memoryCaller(w, r); !ok {
		return
	}
	result, err := memory.Copy(r.Context(), a.store, source, req)
	if err != nil {
		if memoryCallerRejected(w, err) {
			return
		}
		switch {
		case errors.Is(err, memory.ErrCopyRequest):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, memory.ErrRecordNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, memory.ErrRecordConflict), errors.Is(err, memory.ErrDocumentUpdateNeedsOKF):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "memory copy failed")
		}
		return
	}
	writeJSON(w, result)
}
