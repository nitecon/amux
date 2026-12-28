package gateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func (a *Gateway) registerConversationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/projects/{ident}/tasks/{id}/conversations", a.createConversation)
	mux.HandleFunc("POST /v1/projects/{ident}/conversations", a.createConversation)
	mux.HandleFunc("GET /v1/projects/{ident}/tasks/{id}/conversations", a.listConversations)
	mux.HandleFunc("GET /v1/projects/{ident}/conversations", a.listConversations)
	mux.HandleFunc("GET /v1/projects/{ident}/conversation-approvals", a.conversationApprovals)
	mux.HandleFunc("GET /v1/projects/{ident}/conversations/{conversation}", a.getConversation)
	mux.HandleFunc("PUT /v1/projects/{ident}/conversations/{conversation}/session", a.bindConversation)
	mux.HandleFunc("POST /v1/projects/{ident}/conversations/{conversation}/restart-missing-session", a.restartMissingTaskThread)
	mux.HandleFunc("POST /v1/projects/{ident}/conversations/{conversation}/resume", a.resumeConversation)
	mux.HandleFunc("GET /v1/projects/{ident}/conversations/{conversation}/append", a.conversationAppendStream)
	mux.HandleFunc("POST /v1/projects/{ident}/conversations/{conversation}/reset", a.resetStandaloneConversation)
	mux.HandleFunc("GET /v1/projects/{ident}/conversations/{conversation}/events", a.conversationEvents)
	mux.HandleFunc("GET /v1/projects/{ident}/conversations/{conversation}/stream", a.conversationStream)
}

func (a *Gateway) restartMissingTaskThread(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.conversationActor(w, r)
	if !ok {
		return
	}
	var req *struct {
		NativeSessionID string `json:"native_session_id"`
		Generation      int64  `json:"generation"`
	}
	if !readTaskRequest(w, r, &req) {
		return
	}
	if req == nil {
		writeError(w, 400, "missing session expectation required")
		return
	}
	marker := conversation.MissingThreadRecoveryEvent(req.NativeSessionID, actor.SessionID, req.Generation)
	c, err := a.store.RestartMissingTaskThread(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), req.NativeSessionID, req.Generation, actor, marker)
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, c)
}

func (a *Gateway) conversationApprovals(w http.ResponseWriter, r *http.Request) {
	result, err := a.store.ConversationApprovals(r.Context(), r.PathValue("ident"))
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, result)
}
func conversationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrConversationNotFound), errors.Is(err, storage.ErrTaskNotFound):
		writeError(w, 404, "conversation or task not found")
	case errors.Is(err, storage.ErrConversationInput):
		writeError(w, 400, err.Error())
	case errors.Is(err, storage.ErrConversationConflict), errors.Is(err, storage.ErrTaskConflict), errors.Is(err, storage.ErrTaskOwnership):
		writeError(w, 409, err.Error())
	default:
		writeError(w, 500, "conversation operation failed")
	}
}
func (a *Gateway) conversationActor(w http.ResponseWriter, r *http.Request) (*agent.Origin, bool) {
	actor, ok := requestActor(w, r)
	if !ok {
		return nil, false
	}
	if actor == nil {
		writeError(w, 400, "conversation writes require complete agent origin headers")
		return nil, false
	}
	if id := r.PathValue("conversation"); id != "" {
		allowed, err := a.store.FleetConversationWriteAllowed(r.Context(), id, auth.PrincipalID(r.Context()))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "check conversation owner")
			return nil, false
		}
		if !allowed {
			writeError(w, http.StatusForbidden, "conversation belongs to a different enrolled client")
			return nil, false
		}
	}
	return actor, true
}
func (a *Gateway) createConversation(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.conversationActor(w, r)
	if !ok {
		return
	}
	goal, err := selectedTaskGoal(r.Header)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid task goal")
		return
	}
	project, taskID := r.PathValue("ident"), r.PathValue("id")
	if taskID == "" && goal != nil && *goal != "" {
		writeError(w, http.StatusBadRequest, "a task goal requires a task")
		return
	}
	c, err := a.store.CreateConversationWithPrincipal(r.Context(), project, taskID, actor, goal, auth.PrincipalID(r.Context()))
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, c)
}
func (a *Gateway) getConversation(w http.ResponseWriter, r *http.Request) {
	c, err := a.store.Conversation(r.Context(), r.PathValue("ident"), r.PathValue("conversation"))
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, c)
}

func (a *Gateway) listConversations(w http.ResponseWriter, r *http.Request) {
	after := ""
	limit := 100
	for key, entries := range r.URL.Query() {
		if len(entries) != 1 {
			writeError(w, 400, "invalid conversation list query")
			return
		}
		switch key {
		case "after_id":
			after = entries[0]
		case "limit":
			n, err := strconv.Atoi(entries[0])
			if err != nil || n < 1 || n > 1000 {
				writeError(w, 400, "invalid conversation list limit")
				return
			}
			limit = n
		default:
			writeError(w, 400, "invalid conversation list query")
			return
		}
	}
	project, taskID := r.PathValue("ident"), r.PathValue("id")
	var items []storage.Conversation
	var err error
	if taskID == "" {
		items, err = a.store.ProjectConversations(r.Context(), project, after, limit)
	} else {
		items, err = a.store.TaskConversations(r.Context(), project, taskID, after, limit)
	}
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, items)
}
func (a *Gateway) bindConversation(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.conversationActor(w, r)
	if !ok {
		return
	}
	var req *struct {
		NativeSessionID string `json:"native_session_id"`
		Generation      int64  `json:"generation"`
	}
	if !readTaskRequest(w, r, &req) {
		return
	}
	if req == nil {
		writeError(w, 400, "session binding is required")
		return
	}
	c, err := a.store.BindThreadSession(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), req.NativeSessionID, req.Generation, actor, auth.PrincipalID(r.Context()))
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, c)
}
func (a *Gateway) resumeConversation(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.conversationActor(w, r)
	if !ok {
		return
	}
	var req *struct {
		PreviousInstanceID string `json:"previous_instance_id"`
		Generation         int64  `json:"generation"`
	}
	if !readTaskRequest(w, r, &req) {
		return
	}
	if req == nil || req.PreviousInstanceID == "" {
		writeError(w, 400, "previous_instance_id is required")
		return
	}
	c, err := a.store.ResumeThread(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), req.PreviousInstanceID, req.Generation, actor)
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, c)
}
func (a *Gateway) resetStandaloneConversation(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.conversationActor(w, r)
	if !ok {
		return
	}
	var req *struct {
		Generation int64 `json:"generation"`
	}
	if !readTaskRequest(w, r, &req) {
		return
	}
	if req == nil || req.Generation < 1 {
		writeError(w, 400, "expected conversation generation is required")
		return
	}
	info, err := a.store.ResetStandaloneThread(r.Context(), r.PathValue("ident"), r.PathValue("conversation"), req.Generation, actor)
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, info)
}

func (a *Gateway) conversationAppendStream(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.conversationActor(w, r)
	if !ok {
		return
	}
	project, id := r.PathValue("ident"), r.PathValue("conversation")
	thread, err := a.store.Conversation(r.Context(), project, id)
	if err != nil {
		conversationError(w, err)
		return
	}
	if thread.Owner != *actor {
		conversationError(w, storage.ErrTaskOwnership)
		return
	}
	a.withStream(w, r, 5<<20, func(ctx context.Context, c *websocket.Conn) {
		for {
			var request conversation.Append
			if err := wsjson.Read(ctx, c, &request); err != nil {
				return
			}
			event, err := a.store.AppendThreadEvent(ctx, project, id, request.Generation, request.ID, request.Event, actor)
			receipt := conversation.AppendReceipt{ID: request.ID, Generation: request.Generation, Status: http.StatusOK}
			switch {
			case err == nil:
				receipt.Sequence = event.Sequence
			case errors.Is(err, storage.ErrConversationInput):
				receipt.Status = http.StatusBadRequest
			case errors.Is(err, storage.ErrTaskOwnership), errors.Is(err, storage.ErrConversationConflict):
				receipt.Status = http.StatusConflict
			case errors.Is(err, storage.ErrConversationNotFound):
				receipt.Status = http.StatusNotFound
			default:
				receipt.Status = http.StatusInternalServerError
			}
			if err := sendFrame(ctx, c, receipt); err != nil || receipt.Status != http.StatusOK {
				return
			}
		}
	})
}

// replayRange reads a page cursor: `after` pages forward and `before` pages
// back. A request names at most one of them; before is 0 when absent.
func replayRange(w http.ResponseWriter, r *http.Request) (generation, after, before int64, limit int, ok bool) {
	values := r.URL.Query()
	limit = 100
	for key, entries := range values {
		if (key != "after" && key != "before" && key != "limit" && key != "generation") || len(entries) != 1 {
			writeError(w, 400, "invalid replay query")
			return 0, 0, 0, 0, false
		}
		n, err := strconv.ParseInt(entries[0], 10, 64)
		if err != nil || n < 0 {
			writeError(w, 400, "invalid replay range")
			return 0, 0, 0, 0, false
		}
		switch key {
		case "after":
			after = n
		case "before":
			if n < 1 {
				writeError(w, 400, "invalid replay range")
				return 0, 0, 0, 0, false
			}
			before = n
		case "generation":
			if n < 1 {
				writeError(w, 400, "invalid conversation generation")
				return 0, 0, 0, 0, false
			}
			generation = n
		case "limit":
			if n < 1 || n > 1000 {
				writeError(w, 400, "invalid replay limit")
				return 0, 0, 0, 0, false
			}
			limit = int(n)
		}
	}
	if before != 0 && values.Has("after") {
		writeError(w, 400, "invalid replay range")
		return 0, 0, 0, 0, false
	}
	return generation, after, before, limit, true
}
func (a *Gateway) conversationEvents(w http.ResponseWriter, r *http.Request) {
	generation, after, before, limit, ok := replayRange(w, r)
	if !ok {
		return
	}
	project, id := r.PathValue("ident"), r.PathValue("conversation")
	var events []storage.ConversationEvent
	var err error
	if before != 0 {
		events, err = a.store.ConversationEventsBefore(r.Context(), project, id, generation, before, limit)
	} else {
		events, err = a.store.ConversationEventsAt(r.Context(), project, id, generation, after, limit)
	}
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, events)
}

// conversationStream replays committed events for a specific generation.
func (a *Gateway) conversationStream(w http.ResponseWriter, r *http.Request) {
	after, afterCommands, generation := int64(0), int64(0), int64(0)
	for key, entries := range r.URL.Query() {
		if (key != "after" && key != "after_commands" && key != "generation") || len(entries) != 1 {
			writeError(w, 400, "invalid conversation cursor")
			return
		}
		n, err := strconv.ParseInt(entries[0], 10, 64)
		if err != nil || n < 0 {
			writeError(w, 400, "invalid conversation cursor")
			return
		}
		switch key {
		case "after":
			after = n
		case "after_commands":
			afterCommands = n
		case "generation":
			generation = n
		}
	}
	project, id := r.PathValue("ident"), r.PathValue("conversation")
	bound, err := a.store.Conversation(r.Context(), project, id)
	if err != nil {
		conversationError(w, err)
		return
	}
	if (generation != 0 && generation != bound.Generation) || after > bound.Watermark {
		conversationError(w, storage.ErrConversationConflict)
		return
	}
	knownOwner := bound.Owner
	a.withStream(w, r, streamFrameBytes, func(parent context.Context, c *websocket.Conn) {
		ctx := c.CloseRead(parent)
		if err := sendFrame(ctx, c, map[string]any{"type": "ready", "version": 1, "conversation_id": id, "generation": bound.Generation, "after": after, "after_commands": afterCommands, "owner": knownOwner}); err != nil {
			return
		}
		heartbeat := time.NewTicker(20 * time.Second)
		defer heartbeat.Stop()
		for {
			changed := a.store.ConversationChanges()
			current, err := a.store.Conversation(ctx, project, id)
			if err != nil {
				return
			}
			if current.Generation != bound.Generation {
				_ = sendFrame(ctx, c, map[string]any{"type": "reset", "version": 1, "conversation_id": id, "generation": current.Generation})
				return
			}
			if current.Owner != knownOwner {
				if err := sendFrame(ctx, c, map[string]any{"type": "owner", "version": 1, "owner": current.Owner}); err != nil {
					return
				}
				knownOwner = current.Owner
			}
			events, err := a.store.ConversationEventsAt(ctx, project, id, bound.Generation, after, 100)
			if errors.Is(err, storage.ErrConversationConflict) {
				continue
			}
			if err != nil {
				return
			}
			for _, event := range events {
				if err := sendFrame(ctx, c, map[string]any{"type": "event", "version": 1, "event": event}); err != nil {
					return
				}
				after = event.Sequence
			}
			commands, err := a.store.ConversationCommandSnapshots(ctx, project, id, afterCommands, 100)
			if err != nil {
				return
			}
			for _, command := range commands {
				if err := sendFrame(ctx, c, map[string]any{"type": "command", "version": 1, "command": command}); err != nil {
					return
				}
				afterCommands = command.Revision
			}
			if len(events) > 0 || len(commands) > 0 {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
				continue
			case <-heartbeat.C:
				pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := c.Ping(pingCtx)
				cancel()
				if err != nil {
					return
				}
			}
		}
	})
}
