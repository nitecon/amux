package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

const gatewayMemoryOKFCapability = "okf-markdown-v1"

// conversationHeader names the conversation of a bound execution on requests
// whose path does not.
const conversationHeader = "X-Agent-Conversation-Id"

func (a *Gateway) registerGatewayMemoryReadRoutes(mux *http.ServeMux) {
	a.registerGatewayMemoryMoveRoutes(mux)
	a.registerGatewayMemoryCopyRoutes(mux)
	a.registerGatewayMemoryOKFCreateRoutes(mux)
	mux.HandleFunc("GET /v1/projects/{ident}/memories", memoryRead(a.listGatewayMemories))
	mux.HandleFunc("GET /v1/projects/{ident}/memories/{id}", memoryRead(a.readGatewayMemory))
	mux.HandleFunc("POST /v1/projects/{ident}/memories/pull", memoryRead(a.pullGatewayMemories))
	mux.HandleFunc("POST /v1/projects/{ident}/memories/search", memoryRead(a.retrieveGatewayMemories))
	mux.HandleFunc("POST /v1/projects/{ident}/memories/rebuild", memoryRead(a.rebuildGatewayMemorySearch))
	mux.HandleFunc("POST /v1/projects/{ident}/memories/prune", a.pruneGatewayMemories)
	mux.HandleFunc("POST /v1/projects/{ident}/memories/import", a.importCurrentMemories)
	mux.HandleFunc("POST /v1/projects/{ident}/memories", a.pushGatewayMemories)
	mux.HandleFunc("POST /v1/projects/{ident}/memories/push", a.pushGatewayMemories)
	mux.HandleFunc("GET /v1/memories/projects", memoryRead(a.discoverGatewayMemoryProjects))
	mux.HandleFunc("GET /v1/memories/capabilities", gatewayMemoryCapabilities)
}

type gatewayMemoryPushWireRequest struct {
	Memories []memory.PushItem `json:"memories"`
}

func gatewayMemoryCapabilities(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"version": 1,
		"capabilities": []map[string]any{{
			"id": gatewayMemoryOKFCapability, "version": 1, "format": "okf-markdown",
			"request_header":     "X-Memory-Capabilities",
			"max_envelope_bytes": memory.OKFMaxEnvelopeBytes,
			"max_document_bytes": memory.OKFMaxDocumentBytes,
			"max_depth":          memory.OKFMaxDepth,
			"max_nodes":          memory.OKFMaxNodes,
		}},
	})
}

func (a *Gateway) pushGatewayMemories(w http.ResponseWriter, r *http.Request) {
	request := gatewayMemoryPushWireRequest{}
	if !decodeGatewayMemoryPushRequest(w, r, &request) {
		return
	}
	if len(request.Memories) > memory.PushBatchLimit {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("memory push batch exceeds %d records", memory.PushBatchLimit))
		return
	}
	ident := projectid.NormalizeIdent(r.PathValue("ident"))
	r, source, ok := a.memoryCaller(w, r)
	if !ok {
		return
	}
	if source.ClientID == nil {
		// Earlier clients named their link identity in this header.
		source.ClientID = optionalMemoryHeader(r, "X-Agent-ID")
	}
	response, err := memory.Push(r.Context(), a.store, ident, source, request.Memories)
	if err != nil {
		if memoryCallerRejected(w, err) {
			return
		}
		writeError(w, http.StatusInternalServerError, "memory push failed")
		return
	}
	writeJSON(w, response)
}

// memoryCaller attributes a memory write. Complete X-Agent origin headers name
// a bound agent, validated like a task mutation and resolved to its registered
// identity; X-Agent-Conversation-Id names the conversation that fences it. A
// request without an origin comes from the human caller, recorded as "user"
// like human task comments. The returned request carries the execution, so the
// memory transaction validates it again before writing.
func (a *Gateway) memoryCaller(w http.ResponseWriter, r *http.Request) (*http.Request, memory.PushSource, bool) {
	origin, err := agentOrigin(r.Header)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return r, memory.PushSource{}, false
	}
	id := "user"
	if origin != nil {
		conversation := strings.TrimSpace(r.Header.Get(conversationHeader))
		if conversation != "" && uuid.Validate(conversation) != nil {
			writeError(w, http.StatusBadRequest, "invalid "+conversationHeader)
			return r, memory.PushSource{}, false
		}
		attribution, err := a.store.AgentForAction(r.Context(), *origin, conversation)
		if err != nil {
			taskError(w, err)
			return r, memory.PushSource{}, false
		}
		id = origin.SessionID
		if attribution != nil {
			id = attribution.AgentID
		}
		r = r.WithContext(storage.WithActionExecution(r.Context(), *origin, conversation))
	}
	return r, memory.PushSource{
		AgentID: &id, Hostname: optionalMemoryHeader(r, "X-Agent-Hostname"),
		ClientID: optionalMemoryHeader(r, "X-Memory-Client-ID"), ClientVersion: optionalMemoryHeader(r, "X-Memory-Client-Version"),
	}, true
}

// memoryCallerRejected answers a write whose execution was refused by the
// in-transaction check.
func memoryCallerRejected(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, storage.ErrTaskOwnership) {
		return false
	}
	taskError(w, err)
	return true
}

// memoryRead rejects malformed caller identity before a read. Reads record no
// caller, so a well-formed request is served exactly as before.
func memoryRead(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, err := agentOrigin(r.Header); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		next(w, r)
	}
}

func optionalMemoryHeader(r *http.Request, name string) *string {
	value := strings.TrimSpace(r.Header.Get(name))
	if value == "" {
		return nil
	}
	return &value
}

func decodeGatewayMemoryPushRequest(w http.ResponseWriter, r *http.Request, request *gatewayMemoryPushWireRequest) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		writeError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if err := decoder.Decode(request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		writeError(w, http.StatusBadRequest, "request must contain one JSON object")
		return false
	}
	if request.Memories == nil {
		request.Memories = []memory.PushItem{}
	}
	return true
}

func (a *Gateway) listGatewayMemories(w http.ResponseWriter, r *http.Request) {
	filters, err := gatewayMemoryFilters(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	projectIdent, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	response, err := memory.Search(r.Context(), a.store, projectIdent, filters)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "memory search failed")
		return
	}
	if !gatewayMemoryOKFRequested(r) {
		for i := range response.Memories {
			response.Memories[i].ConceptHash = nil
			response.Memories[i].OKF = nil
		}
	}
	writeJSON(w, response)
}

func (a *Gateway) pullGatewayMemories(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeGatewayMemoryPullRequest(w, r)
	if !ok {
		return
	}
	projectIdent, ok := a.gatewayMemoryProject(w, r)
	if !ok {
		return
	}
	response, err := memory.Pull(r.Context(), a.store, projectIdent, request)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "memory pull failed")
		return
	}
	if !gatewayMemoryOKFRequested(r) {
		for i := range response.Memories {
			response.Memories[i].ConceptHash = nil
			response.Memories[i].OKF = nil
		}
	}
	writeJSON(w, response)
}

func (a *Gateway) gatewayMemoryProject(w http.ResponseWriter, r *http.Request) (string, bool) {
	project, found, err := memory.ResolveProject(r.Context(), a.store, r.PathValue("ident"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "project lookup failed")
		return "", false
	}
	if !found {
		writeError(w, http.StatusNotFound, "project not found")
		return "", false
	}
	return project, true
}

func (a *Gateway) discoverGatewayMemoryProjects(w http.ResponseWriter, r *http.Request) {
	response, err := memory.Projects(r.Context(), a.store)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "memory project discovery failed")
		return
	}
	writeJSON(w, response)
}

func gatewayMemoryFilters(query url.Values) (memory.SearchFilters, error) {
	for _, key := range []string{"q", "type", "memory_type", "tag", "since_revision", "limit", "include_tombstones"} {
		if len(query[key]) > 1 {
			return memory.SearchFilters{}, fmt.Errorf("duplicate memory query parameter")
		}
	}
	if len(query["type"]) != 0 && len(query["memory_type"]) != 0 {
		return memory.SearchFilters{}, fmt.Errorf("duplicate memory query parameter")
	}
	filters := memory.SearchFilters{Query: query.Get("q"), Tag: query.Get("tag")}
	filters.MemoryType = query.Get("type")
	if filters.MemoryType == "" {
		filters.MemoryType = query.Get("memory_type")
	}
	if value, ok := query["since_revision"]; ok {
		revision, err := strconv.ParseInt(value[0], 10, 64)
		if err != nil {
			return memory.SearchFilters{}, fmt.Errorf("invalid since_revision")
		}
		filters.SinceRevision = &revision
	}
	if value, ok := query["limit"]; ok {
		limit, err := strconv.ParseUint(value[0], 10, 64)
		if err != nil {
			return memory.SearchFilters{}, fmt.Errorf("invalid limit")
		}
		filters.Limit = &limit
	}
	if value, ok := query["include_tombstones"]; ok {
		switch value[0] {
		case "true":
			filters.IncludeTombstones = true
		case "false":
		default:
			return memory.SearchFilters{}, fmt.Errorf("invalid include_tombstones")
		}
	}
	return filters, nil
}

func gatewayMemoryOKFRequested(r *http.Request) bool {
	for _, capability := range strings.Split(r.Header.Get("X-Memory-Capabilities"), ",") {
		if strings.TrimSpace(capability) == gatewayMemoryOKFCapability {
			return true
		}
	}
	return false
}

type gatewayMemoryPullWireRequest struct {
	SinceRevision     *int64                 `json:"since_revision"`
	Known             []memory.KnownRevision `json:"known"`
	PageSize          *uint64                `json:"page_size"`
	IncludeTombstones *bool                  `json:"include_tombstones"`
}

func decodeGatewayMemoryPullRequest(w http.ResponseWriter, r *http.Request) (memory.PullRequest, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return memory.PullRequest{}, false
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		writeError(w, http.StatusBadRequest, "invalid request")
		return memory.PullRequest{}, false
	}
	var wire gatewayMemoryPullWireRequest
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if err := decoder.Decode(&wire); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return memory.PullRequest{}, false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		writeError(w, http.StatusBadRequest, "request must contain one JSON object")
		return memory.PullRequest{}, false
	}
	includeTombstones := true
	if wire.IncludeTombstones != nil {
		includeTombstones = *wire.IncludeTombstones
	}
	return memory.PullRequest{
		SinceRevision: wire.SinceRevision, Known: wire.Known, PageSize: wire.PageSize,
		IncludeTombstones: includeTombstones,
	}, true
}
