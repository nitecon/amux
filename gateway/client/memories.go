package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func memoriesPath(project string) string {
	return "/v1/projects/" + url.PathEscape(project) + "/memories"
}

// GetMemory returns one scoped current record and records its aggregate usage.
func (c *Client) GetMemory(ctx context.Context, project, id string) (storage.GatewayMemory, error) {
	var record storage.GatewayMemory
	if strings.TrimSpace(project) == "" {
		return record, ErrInvalidMemoryProject
	}
	if err := memory.ValidateRecordID(id); err != nil {
		return record, err
	}
	err := c.do(ctx, http.MethodGet, memoriesPath(project)+"/"+url.PathEscape(id), nil, nil, &record)
	return record, err
}

// RetrieveMemories ranks the selected project, global guidance and prior art.
func (c *Client) RetrieveMemories(ctx context.Context, project string, request memory.RetrievalRequest) (*memory.RetrievalResponse, error) {
	if strings.TrimSpace(project) == "" {
		return nil, ErrInvalidMemoryProject
	}
	if err := memory.ValidateRetrievalRequest(request); err != nil {
		return nil, err
	}
	var response memory.RetrievalResponse
	if err := c.do(ctx, http.MethodPost, memoriesPath(project)+"/search", request, nil, &response); err != nil {
		return nil, memorySearchError(err)
	}
	return &response, nil
}

// RebuildMemorySearch rebuilds the selected project's ranked corpus. Its
// potentially long duration is controlled by ctx, not the normal HTTP timeout.
func (c *Client) RebuildMemorySearch(ctx context.Context, project string) (*memory.RebuildResult, error) {
	if strings.TrimSpace(project) == "" {
		return nil, ErrInvalidMemoryProject
	}
	longClient := *c
	longHTTP := *c.http
	longHTTP.Timeout = 0
	longClient.http = &longHTTP
	var response memory.RebuildResult
	if err := longClient.do(ctx, http.MethodPost, memoriesPath(project)+"/rebuild", struct{}{}, nil, &response); err != nil {
		return nil, memorySearchError(err)
	}
	return &response, nil
}

func memorySearchError(err error) error {
	var response *HTTPError
	if !errors.As(err, &response) {
		return err
	}
	switch response.Code {
	case "memory_search_index_incomplete":
		return fmt.Errorf("%w: %w", memory.ErrSearchIndexIncomplete, err)
	case "memory_search_unavailable":
		return fmt.Errorf("%w: %w", memory.ErrSearchUnavailable, err)
	case "memory_search_response_too_large":
		return fmt.Errorf("memory search response exceeds the wire limit; reduce the result limit: %w: %w", ErrResponseTooLarge, err)
	default:
		return err
	}
}

// SearchMemories reads gateway memories using the server's supported filters.
// An empty filter lists the first page of memories for the project.
func (c *Client) SearchMemories(ctx context.Context, project string, filters memory.SearchFilters) (*memory.SearchResponse, error) {
	if strings.TrimSpace(project) == "" {
		return nil, ErrInvalidMemoryProject
	}
	query := make(url.Values)
	if filters.Query != "" {
		query.Set("q", filters.Query)
	}
	if filters.MemoryType != "" {
		query.Set("type", filters.MemoryType)
	}
	if filters.Tag != "" {
		query.Set("tag", filters.Tag)
	}
	if filters.SinceRevision != nil {
		query.Set("since_revision", strconv.FormatInt(*filters.SinceRevision, 10))
	}
	if filters.Limit != nil {
		query.Set("limit", strconv.FormatUint(*filters.Limit, 10))
	}
	if filters.IncludeTombstones {
		query.Set("include_tombstones", "true")
	}
	path := memoriesPath(project)
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var response memory.SearchResponse
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// memoryWriteHeaders names this machine for the source fields of a written
// record. The caller identity itself travels in the client origin headers.
func memoryWriteHeaders() http.Header {
	headers := make(http.Header)
	if _, host := agent.MachineMetadata(); host != nil {
		headers.Set("X-Agent-Hostname", *host)
	}
	return headers
}

type memoryPushRequest struct {
	Memories []memory.PushItem `json:"memories"`
}

// PushMemories submits a revision-aware batch to the gateway memory endpoint.
func (c *Client) PushMemories(ctx context.Context, project string, items []memory.PushItem) (*memory.PushResponse, error) {
	return c.PushMemoriesWithSource(ctx, project, memory.PushSource{}, items)
}

// PushMemoriesWithSource sends the client link fields of source. The gateway
// records the authenticated caller as the source agent, so source.AgentID and
// source.Hostname are not sent.
func (c *Client) PushMemoriesWithSource(ctx context.Context, project string, source memory.PushSource, items []memory.PushItem) (*memory.PushResponse, error) {
	if strings.TrimSpace(project) == "" {
		return nil, ErrInvalidMemoryProject
	}
	var response memory.PushResponse
	path := memoriesPath(project) + "/push"
	headers := memoryWriteHeaders()
	for name, value := range map[string]*string{
		"X-Memory-Client-ID": source.ClientID, "X-Memory-Client-Version": source.ClientVersion,
	} {
		if value != nil && strings.TrimSpace(*value) != "" {
			headers.Set(name, strings.TrimSpace(*value))
		}
	}
	if err := c.doWithHeaders(ctx, http.MethodPost, path, memoryPushRequest{Memories: items}, headers, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

type memoryPullRequest struct {
	SinceRevision     *int64                 `json:"since_revision,omitempty"`
	Known             []memory.KnownRevision `json:"known,omitempty"`
	PageSize          *uint64                `json:"page_size,omitempty"`
	IncludeTombstones bool                   `json:"include_tombstones"`
}

// PullMemories reads a revision page and reports conflicts against known local
// revisions. IncludeTombstones is sent explicitly, including false.
func (c *Client) PullMemories(ctx context.Context, project string, request memory.PullRequest) (*memory.PullResponse, error) {
	if strings.TrimSpace(project) == "" {
		return nil, ErrInvalidMemoryProject
	}
	wire := memoryPullRequest{
		SinceRevision: request.SinceRevision, Known: request.Known,
		PageSize: request.PageSize, IncludeTombstones: request.IncludeTombstones,
	}
	var response memory.PullResponse
	if err := c.doWithHeaders(ctx, http.MethodPost, memoriesPath(project)+"/pull", wire, http.Header{
		"X-Memory-Capabilities": {"okf-markdown-v1"},
	}, &response); err != nil {
		if errors.Is(err, ErrResponseTooLarge) {
			return nil, memory.ErrRecordPageTooLarge
		}
		return nil, err
	}
	return &response, nil
}

// MemoryProjects reads the gateway's durable-memory scope inventory.
func (c *Client) MemoryProjects(ctx context.Context) (*memory.ProjectsResponse, error) {
	var response memory.ProjectsResponse
	err := c.do(ctx, http.MethodGet, "/v1/memories/projects", nil, nil, &response)
	return &response, err
}

var ErrInvalidMemoryProject = errors.New("memory project is required")
