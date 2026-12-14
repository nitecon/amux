package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
)

type gatewayMemoryMoveWireRequest struct {
	TargetProject string `json:"target_project"`
	BaseRevision  int64  `json:"base_gateway_revision"`
}

func (a *Gateway) registerGatewayMemoryMoveRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/projects/{ident}/memories/{id}/move", a.moveGatewayMemory)
	mux.HandleFunc("POST /v1/projects/{ident}/memories/move", a.moveGatewayMemoryScope)
}

func (a *Gateway) moveGatewayMemoryScope(w http.ResponseWriter, r *http.Request) {
	var wire struct {
		TargetProject string `json:"target_project"`
		BaseRevision  *int64 `json:"base_scope_revision"`
		Apply         bool   `json:"apply"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&wire) != nil || decoder.Decode(&extra) != io.EOF || wire.TargetProject == "" || wire.TargetProject != projectid.NormalizeIdent(wire.TargetProject) || wire.BaseRevision == nil || *wire.BaseRevision < 0 {
		writeError(w, http.StatusBadRequest, "invalid memory scope move request")
		return
	}
	rawSource := r.PathValue("ident")
	if rawSource == "" || rawSource != projectid.NormalizeIdent(rawSource) {
		writeError(w, http.StatusBadRequest, "invalid source project")
		return
	}
	source, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	target, found, err := memory.ResolveProject(r.Context(), a.store, wire.TargetProject)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "memory project lookup failed")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "destination project not found")
		return
	}
	r, caller, ok := a.memoryCaller(w, r)
	if !ok {
		return
	}
	request := memory.MoveScopeRequest{TargetProject: target, BaseRevision: *wire.BaseRevision, Apply: wire.Apply, Source: caller}
	response, err := memory.MoveScope(r.Context(), a.store, source, request)
	if err != nil {
		if memoryCallerRejected(w, err) {
			return
		}
		switch {
		case errors.Is(err, memory.ErrMoveRequest):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, memory.ErrRecordNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, memory.ErrRecordConflict), errors.Is(err, memory.ErrDocumentUpdateNeedsOKF):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "memory scope move failed")
		}
		return
	}
	writeJSON(w, response)
}

func (a *Gateway) moveGatewayMemory(w http.ResponseWriter, r *http.Request) {
	var request gatewayMemoryMoveWireRequest
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid memory move request")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF || request.TargetProject == "" || request.TargetProject != projectid.NormalizeIdent(request.TargetProject) || request.BaseRevision < 1 {
		writeError(w, http.StatusBadRequest, "invalid memory move request")
		return
	}
	rawSource := r.PathValue("ident")
	if rawSource == "" || rawSource != projectid.NormalizeIdent(rawSource) {
		writeError(w, http.StatusBadRequest, "invalid source project")
		return
	}
	source, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	target, found, err := memory.ResolveProject(r.Context(), a.store, request.TargetProject)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "memory project lookup failed")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "destination project not found")
		return
	}
	r, caller, ok := a.memoryCaller(w, r)
	if !ok {
		return
	}
	response, err := memory.Move(r.Context(), a.store, source, memory.MoveRequest{
		GatewayMemoryID: r.PathValue("id"), TargetProject: target, BaseRevision: request.BaseRevision, Source: caller,
	})
	if err != nil {
		if memoryCallerRejected(w, err) {
			return
		}
		switch {
		case errors.Is(err, memory.ErrMoveRequest):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, memory.ErrRecordNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, memory.ErrRecordConflict):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, memory.ErrDocumentUpdateNeedsOKF):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "memory move failed")
		}
		return
	}
	writeJSON(w, response)
}
