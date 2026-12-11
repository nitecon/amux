package memory

import (
	"context"
	"encoding/json"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

type SearchFilters struct {
	Query, MemoryType, Tag string
	SinceRevision          *int64
	IncludeTombstones      bool
	Limit                  *uint64
}
type SearchResponse struct {
	ProjectIdent   string                  `json:"project_ident"`
	ServerRevision int64                   `json:"server_revision"`
	Memories       []storage.GatewayMemory `json:"memories"`
}
type Project struct {
	ProjectIdent   string `json:"project_ident"`
	MemoryCount    int64  `json:"memory_count"`
	ServerRevision int64  `json:"server_revision"`
}
type ProjectsResponse struct {
	Projects []Project `json:"projects"`
}
type KnownRevision struct {
	GatewayMemoryID string  `json:"gateway_memory_id"`
	ServerRevision  int64   `json:"server_revision"`
	ContentHash     *string `json:"content_hash"`
}
type Conflict struct {
	GatewayMemoryID      string `json:"gateway_memory_id"`
	BaseGatewayRevision  int64  `json:"base_gateway_revision"`
	RemoteServerRevision int64  `json:"remote_server_revision"`
	RemoteContentHash    string `json:"remote_content_hash"`
	RemoteUpdatedAt      int64  `json:"remote_updated_at"`
	Reason               string `json:"reason"`
}
type Tombstone struct {
	GatewayMemoryID     string  `json:"gateway_memory_id"`
	ServerRevision      int64   `json:"server_revision"`
	ProjectIdent        string  `json:"project_ident"`
	ContentHash         string  `json:"content_hash"`
	TombstonedAt        int64   `json:"tombstoned_at"`
	UpdatedAt           int64   `json:"updated_at"`
	SourceAgentID       *string `json:"source_agent_id"`
	SourceHostname      *string `json:"source_hostname"`
	SourceClient        *string `json:"source_client"`
	SourceClientVersion *string `json:"source_client_version"`
}
type PullRequest struct {
	SinceRevision     *int64
	Known             []KnownRevision
	PageSize          *uint64
	IncludeTombstones bool
}
type PullResponse struct {
	ProjectIdent      string                  `json:"project_ident"`
	ServerRevision    int64                   `json:"server_revision"`
	SinceRevision     int64                   `json:"since_revision"`
	NextSinceRevision int64                   `json:"next_since_revision"`
	HasMore           bool                    `json:"has_more"`
	Memories          []storage.GatewayMemory `json:"memories"`
	Tombstones        []Tombstone             `json:"tombstones"`
	Conflicts         []Conflict              `json:"conflicts"`
	MissingIDs        []string                `json:"missing_ids,omitempty"`
}

// ResolveProject accepts the global scope and resolves ordinary project IDs.
func ResolveProject(ctx context.Context, store *storage.Store, project string) (string, bool, error) {
	project = projectid.NormalizeIdent(project)
	if project == GlobalScopeIdent {
		return project, true, nil
	}
	stored, err := store.Project(ctx, project)
	if err != nil {
		return "", false, err
	}
	if stored == nil {
		return "", false, nil
	}
	return stored.Ident, true, nil
}

// Search returns filtered durable records and their project revision.
func Search(ctx context.Context, store *storage.Store, project string, filters SearchFilters) (*SearchResponse, error) {
	project = projectid.NormalizeIdent(project)
	limit := uint64(100)
	if filters.Limit != nil {
		limit = min(500, max(1, *filters.Limit))
	}
	criteria := storage.GatewayMemoryCriteria{MemoryType: strings.ToLower(strings.TrimSpace(filters.MemoryType)), SinceRevision: filters.SinceRevision, IncludeTombstones: filters.IncludeTombstones, Limit: limit}
	if query := strings.TrimSpace(filters.Query); query != "" {
		criteria.TextPattern = "%" + query + "%"
	}
	if tag := strings.TrimSpace(filters.Tag); tag != "" {
		encoded, err := json.Marshal(tag)
		if err != nil {
			return nil, err
		}
		criteria.TagPattern = "%" + string(encoded) + "%"
	}
	response := &SearchResponse{ProjectIdent: project, Memories: []storage.GatewayMemory{}}
	err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		var err error
		response.ServerRevision, err = tx.Revision(ctx, project)
		if err != nil {
			return err
		}
		response.Memories, err = tx.SearchRecords(ctx, project, criteria)
		return err
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}

// Projects returns current memory counts and revisions for each project with
// records. Current matches listing: tombstones and imported records that a
// later memory superseded are not counted.
func Projects(ctx context.Context, store *storage.Store) (*ProjectsResponse, error) {
	response := &ProjectsResponse{Projects: []Project{}}
	err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		rows, err := tx.ProjectRows(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			project := Project{ProjectIdent: row.ProjectIdent, ServerRevision: row.ServerRevision}
			for after := ""; row.MemoryCount > 0; {
				page, err := tx.SearchCorpus(ctx, []string{row.ProjectIdent}, after, 100)
				if err != nil {
					return err
				}
				if len(page) == 0 {
					break
				}
				for _, item := range page {
					hidden, err := currentSuperseded(item.Record)
					if err != nil {
						return err
					}
					if !hidden {
						project.MemoryCount++
					}
				}
				after = page[len(page)-1].Record.ID
			}
			response.Projects = append(response.Projects, project)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}

// Pull returns a revision page and the conflicts for the caller's known records.
func Pull(ctx context.Context, store *storage.Store, project string, request PullRequest) (*PullResponse, error) {
	project = projectid.NormalizeIdent(project)
	since := int64(0)
	if request.SinceRevision != nil && *request.SinceRevision > 0 {
		since = *request.SinceRevision
	}
	page := uint64(100)
	if request.PageSize != nil {
		page = *request.PageSize
	}
	page = min(500, max(1, page))
	response := &PullResponse{ProjectIdent: project, SinceRevision: since, NextSinceRevision: since, Memories: []storage.GatewayMemory{}, Tombstones: []Tombstone{}, Conflicts: []Conflict{}}
	err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		records, err := tx.RecordsAfterRevision(ctx, project, since, request.IncludeTombstones, page+1)
		if err != nil {
			return err
		}
		response.HasMore = uint64(len(records)) > page
		if response.HasMore {
			records = records[:page]
		}
		if len(records) > 0 {
			response.NextSinceRevision = records[len(records)-1].ServerRevision
		}
		response.ServerRevision, err = tx.Revision(ctx, project)
		if err != nil {
			return err
		}
		if !response.HasMore && response.ServerRevision > response.NextSinceRevision {
			response.NextSinceRevision = response.ServerRevision
		}
		for _, record := range records {
			if record.TombstonedAt != nil {
				response.Tombstones = append(response.Tombstones, Tombstone{GatewayMemoryID: record.ID, ServerRevision: record.ServerRevision, ProjectIdent: record.ProjectIdent, ContentHash: record.ContentHash, TombstonedAt: *record.TombstonedAt, UpdatedAt: record.UpdatedAt, SourceAgentID: record.SourceAgentID, SourceHostname: record.SourceHostname, SourceClient: record.SourceClient, SourceClientVersion: record.SourceClientVersion})
			} else {
				response.Memories = append(response.Memories, record)
			}
		}
		for _, known := range request.Known {
			current, exists, err := tx.MemoryVersion(ctx, project, known.GatewayMemoryID)
			if err != nil {
				return err
			}
			if exists && current.Revision > known.ServerRevision {
				response.Conflicts = append(response.Conflicts, Conflict{GatewayMemoryID: known.GatewayMemoryID, BaseGatewayRevision: known.ServerRevision, RemoteServerRevision: current.Revision, RemoteContentHash: current.ContentHash, RemoteUpdatedAt: current.UpdatedAt, Reason: "remote revision moved since base"})
			} else if !exists {
				response.MissingIDs = append(response.MissingIDs, known.GatewayMemoryID)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}
