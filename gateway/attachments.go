package gateway

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nitecon/amux/storage"
)

func (a *Gateway) registerAttachmentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/attachments", a.addAttachment)
	mux.HandleFunc("GET /v1/attachments/{id}", a.attachment)
}

func (a *Gateway) addAttachment(w http.ResponseWriter, r *http.Request) {
	// Base64 expands the stored limit by a third.
	r.Body = http.MaxBytesReader(w, r.Body, 2*storage.MaxAttachmentBytes)
	var request struct {
		Data []byte `json:"data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, storage.ErrInvalidAttachment.Error())
		return
	}
	attachment, err := a.store.AddAttachment(r.Context(), request.Data)
	if errors.Is(err, storage.ErrInvalidAttachment) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot store attachment")
		return
	}
	writeJSON(w, attachment)
}

func (a *Gateway) attachment(w http.ResponseWriter, r *http.Request) {
	attachment, err := a.store.Attachment(r.Context(), r.PathValue("id"))
	if errors.Is(err, storage.ErrAttachmentNotFound) {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot read attachment")
		return
	}
	writeJSON(w, attachment)
}
