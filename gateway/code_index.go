package gateway

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

type codeIndexStore interface {
	Project(context.Context, string) (*storage.Project, error)
	CodeIndex(context.Context, storage.CodeIndexKey) (*storage.CodeIndex, error)
	SaveCodeIndex(context.Context, storage.CodeIndex) error
	DeleteCodeIndex(context.Context, storage.CodeIndexKey) error
}

type codeIndexRoutes struct {
	store codeIndexStore
}

func registerCodeIndexRoutes(mux *http.ServeMux, store codeIndexStore) {
	routes := codeIndexRoutes{store: store}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		mux.HandleFunc(method+" /v1/projects/{ident}/tools/indexes/{checkout}", routes.serve)
	}
}

func (a codeIndexRoutes) serve(w http.ResponseWriter, r *http.Request) {
	project, err := a.store.Project(r.Context(), r.PathValue("ident"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load code index project")
		return
	}
	if project == nil || (project.CanonicalRemote == nil && project.Kind != "adhoc") || (project.CanonicalRemote != nil && *project.CanonicalRemote == "") {
		writeError(w, http.StatusNotFound, "code index repository project not found")
		return
	}
	checkout := r.PathValue("checkout")
	if id, err := uuid.Parse(checkout); err != nil || id.String() != checkout {
		writeError(w, http.StatusBadRequest, "invalid checkout identity")
		return
	}
	ownerScope := codeIndexOwnerScope(r)
	if ownerScope == "" {
		writeError(w, http.StatusUnauthorized, "authenticated code index owner required")
		return
	}
	key := storage.CodeIndexKey{ProjectIdent: project.Ident, OwnerScope: ownerScope, CheckoutID: checkout}
	switch r.Method {
	case http.MethodGet:
		index, err := a.store.CodeIndex(r.Context(), key)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not load code index")
			return
		}
		writeJSON(w, index)
	case http.MethodPut:
		var index storage.CodeIndex
		// Relationship positions make full checkout snapshots substantially larger
		// than symbol-only metadata (amux itself is about 21 MiB).
		if !readJSONRequest(w, r, &index, 64<<20) {
			return
		}
		if index.CheckoutID != checkout {
			writeError(w, http.StatusBadRequest, "code index checkout does not match its route")
			return
		}
		index.OwnerScope = ownerScope
		repository := ""
		if project.CanonicalRemote != nil {
			repository = *project.CanonicalRemote
		}
		if err := tools.ValidateCodeIndex(index, project.Ident, repository); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := a.store.SaveCodeIndex(r.Context(), index); err != nil {
			writeError(w, http.StatusInternalServerError, "could not save code index")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		if err := a.store.DeleteCodeIndex(r.Context(), key); err != nil {
			writeError(w, http.StatusInternalServerError, "could not delete code index")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func codeIndexOwnerScope(r *http.Request) string {
	if machine := auth.EnrolledMachineID(r.Context()); machine != "" {
		return "machine:" + machine
	}
	if principal := auth.PrincipalID(r.Context()); principal != "" {
		return "principal:" + principal
	}
	return ""
}
