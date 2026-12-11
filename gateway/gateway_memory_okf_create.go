package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
)

func (a *Gateway) registerGatewayMemoryOKFCreateRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/projects/{ident}/memories/okf-create", a.createGatewayMemoryOKF)
}
func (a *Gateway) createGatewayMemoryOKF(w http.ResponseWriter, r *http.Request) {
	raw := r.PathValue("ident")
	if raw == "" || raw != projectid.NormalizeIdent(raw) {
		writeError(w, http.StatusBadRequest, "invalid source project")
		return
	}
	project, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	var req memory.OKFCreateRequest
	r.Body = http.MaxBytesReader(w, r.Body, 6<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var extra any
	if dec.Decode(&req) != nil || dec.Decode(&extra) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid OKF create request")
		return
	}
	if r, req.Source, ok = a.memoryCaller(w, r); !ok {
		return
	}
	result, err := memory.CreateOrBootstrapOKF(r.Context(), a.store, project, req)
	if err != nil {
		if memoryCallerRejected(w, err) {
			return
		}
		switch {
		case errors.Is(err, memory.ErrOKFCreateRequest):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, memory.ErrRecordNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, memory.ErrRecordConflict), errors.Is(err, memory.ErrDocumentUpdateNeedsOKF):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "OKF creation failed")
		}
		return
	}
	writeJSON(w, result)
}
