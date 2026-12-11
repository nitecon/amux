package gateway

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"

	"github.com/nitecon/amux/tools"
)

func (a *Gateway) registerKnowledgeAccessRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/projects/{ident}/knowledge/access", a.knowledgeAccess)
}

func (a *Gateway) knowledgeAccess(w http.ResponseWriter, r *http.Request) {
	var request tools.KnowledgeAccessRequest
	if !readJSONRequest(w, r, &request, 16<<20) {
		return
	}
	if err := tools.ValidateKnowledgeAccessRequest(request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Check the maximum response size before mutation so the standard client
	// response limit cannot turn a successful increment into an unreadable receipt.
	bound := tools.KnowledgeAccessResponse{Resources: map[string]tools.KnowledgeAccessValue{}}
	for _, uri := range request.Resources {
		bound.Resources[uri] = tools.KnowledgeAccessValue{AccessCount: math.MaxInt64, BaselineKnown: false}
	}
	for _, item := range request.Imports {
		bound.Resources[item.ResourceURI] = tools.KnowledgeAccessValue{AccessCount: math.MaxInt64, BaselineKnown: false}
	}
	data, err := json.Marshal(bound)
	if err != nil || len(data)+1 > 5<<20 {
		writeError(w, http.StatusBadRequest, "knowledge access response too large; reduce request size")
		return
	}
	project, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	response, err := tools.KnowledgeAccess(r.Context(), a.store, project, request)
	if err != nil {
		switch {
		case errors.Is(err, tools.ErrKnowledgeAccessRequest):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, tools.ErrKnowledgeAccessProject):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, tools.ErrKnowledgeAccessContribution):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "knowledge access failed")
		}
		return
	}
	writeJSON(w, response)
}
