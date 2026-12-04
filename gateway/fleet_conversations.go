package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/nitecon/amux/eventbus"
	"github.com/nitecon/amux/storage"
)

func (a *Gateway) registerFleetConversationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/projects/{ident}/fleet-agents/{agent}/conversation", a.openFleetConversation)
	mux.HandleFunc("GET /v1/fleet/conversations/stream", a.fleetConversationStream)
	mux.HandleFunc("DELETE /v1/projects/{ident}/fleet-conversations/{conversation}", a.closeFleetConversation)
	mux.HandleFunc("POST /v1/projects/{ident}/fleet-conversations/{conversation}/restart-provider", a.restartFleetProviderThread)
	mux.HandleFunc("POST /v1/projects/{ident}/fleet-conversations/{conversation}/reset", a.resetFleetConversation)
}

func (a *Gateway) restartFleetProviderThread(w http.ResponseWriter, r *http.Request) {
	peer := authenticatedSecurePrincipal(r.Context())
	if peer == nil {
		writeError(w, http.StatusForbidden, "fleet chat requires an enrolled client")
		return
	}
	var expect storage.FleetProviderExpectation
	if !readJSONRequest(w, r, &expect, 4<<10) {
		return
	}
	if expect.SessionID == "" || expect.InstanceID == "" || expect.NativeSessionID == "" {
		writeError(w, http.StatusBadRequest, "the exact native thread and execution are required")
		return
	}
	if err := a.store.RestartFleetProviderThread(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), peer.NodeID, expect); err != nil {
		conversationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Gateway) resetFleetConversation(w http.ResponseWriter, r *http.Request) {
	peer := authenticatedSecurePrincipal(r.Context())
	if peer == nil {
		writeError(w, http.StatusForbidden, "fleet chat requires an enrolled client")
		return
	}
	var request struct {
		Generation int64 `json:"generation"`
	}
	if !readJSONRequest(w, r, &request, 4<<10) {
		return
	}
	if request.Generation < 1 {
		writeError(w, http.StatusBadRequest, "conversation generation is required")
		return
	}
	if err := a.store.ResetFleetConversation(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), peer.NodeID, peer.role == "administrator", request.Generation); err != nil {
		conversationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Gateway) closeFleetConversation(w http.ResponseWriter, r *http.Request) {
	peer := authenticatedSecurePrincipal(r.Context())
	if peer == nil {
		writeError(w, http.StatusForbidden, "fleet chat requires an enrolled client")
		return
	}
	err := a.store.CloseFleetConversation(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), peer.NodeID, peer.role == "administrator")
	if errors.Is(err, storage.ErrTaskOwnership) {
		writeError(w, http.StatusForbidden, "conversation belongs to a different enrolled client")
		return
	}
	if err != nil {
		conversationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Gateway) openFleetConversation(w http.ResponseWriter, r *http.Request) {
	if authenticatedSecurePrincipal(r.Context()) == nil {
		writeError(w, http.StatusForbidden, "fleet chat requires an enrolled client")
		return
	}
	info, err := a.store.OpenFleetConversation(r.Context(), r.PathValue("ident"), r.PathValue("agent"), time.Now().UTC())
	if errors.Is(err, storage.ErrFleetAgentUnavailable) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, info)
}

func (a *Gateway) fleetConversationStream(w http.ResponseWriter, r *http.Request) {
	peer := authenticatedSecurePrincipal(r.Context())
	if peer == nil {
		writeError(w, http.StatusForbidden, "fleet chat requires an enrolled client")
		return
	}
	a.withStream(w, r, 4096, func(ctx context.Context, connection *websocket.Conn) {
		sub := a.store.EventBus().Subscribe(32)
		defer sub.Unsubscribe()
		closed := connection.CloseRead(ctx)
		send := func() error {
			items, err := a.store.FleetConversations(ctx, peer.NodeID)
			if err != nil {
				return err
			}
			return sendFrame(ctx, connection, struct {
				Version int                         `json:"version"`
				Chats   []storage.FleetConversation `json:"chats"`
			}{1, items})
		}
		if err := send(); err != nil {
			return
		}
		for {
			select {
			case <-closed.Done():
				return
			case event, ok := <-sub.C:
				if !ok {
					return
				}
				if event.Topic == eventbus.ProjectChanged || event.Topic == eventbus.FleetConversationChanged {
					if err := send(); err != nil {
						return
					}
				}
			}
		}
	})
}
