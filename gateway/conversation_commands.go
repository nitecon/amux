package gateway

import (
	"net/http"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/worker/conversation"
)

func (a *Gateway) registerConversationCommandRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/projects/{ident}/worker-task-conversations/pending", a.pendingTaskConversations)
	mux.HandleFunc("POST /v1/projects/{ident}/conversations/{conversation}/commands", a.enqueueConversationCommand)
	mux.HandleFunc("GET /v1/projects/{ident}/conversations/{conversation}/commands", a.conversationCommands)
	mux.HandleFunc("GET /v1/projects/{ident}/conversations/{conversation}/commands/changes", a.conversationCommandChanges)
	mux.HandleFunc("POST /v1/projects/{ident}/conversations/{conversation}/commands/{command}/claim", a.claimConversationCommand)
	mux.HandleFunc("POST /v1/projects/{ident}/conversations/{conversation}/commands/{command}/result", a.finishConversationCommand)
}
func (a *Gateway) pendingTaskConversations(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.conversationActor(w, r)
	if !ok {
		return
	}
	ids, err := a.store.PendingTaskConversations(r.Context(), r.PathValue("ident"), *actor, auth.PrincipalID(r.Context()))
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, ids)
}

func (a *Gateway) enqueueConversationCommand(w http.ResponseWriter, r *http.Request) {
	var req *struct {
		ID      string               `json:"id"`
		Command conversation.Command `json:"command"`
	}
	if !readJSONRequest(w, r, &req, 2<<20) {
		return
	}
	if req == nil {
		writeError(w, 400, "command is required")
		return
	}
	c, err := a.store.EnqueueConversationCommand(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), req.ID, req.Command)
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, c)
}
func (a *Gateway) conversationCommands(w http.ResponseWriter, r *http.Request) {
	_, after, before, limit, ok := replayRange(w, r)
	if !ok {
		return
	}
	if before != 0 {
		writeError(w, 400, "invalid replay query")
		return
	}
	commands, err := a.store.ConversationCommands(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), after, limit)
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, commands)
}
func (a *Gateway) conversationCommandChanges(w http.ResponseWriter, r *http.Request) {
	_, after, before, limit, ok := replayRange(w, r)
	if !ok {
		return
	}
	if before != 0 {
		writeError(w, 400, "invalid replay query")
		return
	}
	changes, err := a.store.ConversationCommandChanges(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), after, limit)
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, changes)
}
func (a *Gateway) claimConversationCommand(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.conversationActor(w, r)
	if !ok {
		return
	}
	c, err := a.store.ClaimConversationCommand(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), r.PathValue("command"), actor)
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, c)
}
func (a *Gateway) finishConversationCommand(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.conversationActor(w, r)
	if !ok {
		return
	}
	var req *struct {
		State string `json:"state"`
	}
	if !readTaskRequest(w, r, &req) {
		return
	}
	if req == nil {
		writeError(w, 400, "command state is required")
		return
	}
	c, err := a.store.FinishConversationCommand(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), r.PathValue("command"), req.State, actor)
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, c)
}
