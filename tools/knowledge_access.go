package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

const KnowledgeAccessLimit = 1000

var ErrKnowledgeAccessRequest = errors.New("invalid knowledge access request")
var ErrKnowledgeAccessProject = errors.New("knowledge project not found")
var ErrKnowledgeAccessContribution = errors.New("knowledge access contribution decreased")

type KnowledgeAccessValue struct {
	AccessCount   int64 `json:"access_count"`
	BaselineKnown bool  `json:"baseline_known"`
}

type KnowledgeAccessContribution struct {
	ResourceURI      string `json:"resource_uri"`
	SourceNamespace  string `json:"source_namespace"`
	SourceResourceID string `json:"source_resource_id"`
	AccessCount      int64  `json:"access_count"`
}

type KnowledgeAccessRequest struct {
	Resources []string                      `json:"resources,omitempty"`
	Increment bool                          `json:"increment,omitempty"`
	Imports   []KnowledgeAccessContribution `json:"imports,omitempty"`
}

type KnowledgeAccessResponse struct {
	Resources map[string]KnowledgeAccessValue `json:"resources"`
}

type KnowledgeAccessGateway interface {
	KnowledgeAccess(context.Context, string, KnowledgeAccessRequest) (*KnowledgeAccessResponse, error)
}

func validKnowledgeAccessKey(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= limit && utf8.ValidString(value)
}

// ValidateKnowledgeAccessRequest bounds a single atomic read, increment, or
// contribution import. Resource URIs and source identities remain opaque.
func ValidateKnowledgeAccessRequest(req KnowledgeAccessRequest) error {
	if (len(req.Resources) == 0) == (len(req.Imports) == 0) || len(req.Resources) > KnowledgeAccessLimit || len(req.Imports) > KnowledgeAccessLimit || (len(req.Imports) > 0 && req.Increment) {
		return ErrKnowledgeAccessRequest
	}
	for _, uri := range req.Resources {
		if !validKnowledgeAccessKey(uri, 8192) {
			return ErrKnowledgeAccessRequest
		}
	}
	seen := map[[3]string]bool{}
	for _, item := range req.Imports {
		key := [3]string{item.ResourceURI, item.SourceNamespace, item.SourceResourceID}
		if !validKnowledgeAccessKey(item.ResourceURI, 8192) || !validKnowledgeAccessKey(item.SourceNamespace, 1024) || !validKnowledgeAccessKey(item.SourceResourceID, 1024) || item.AccessCount < 0 || seen[key] {
			return ErrKnowledgeAccessRequest
		}
		seen[key] = true
	}
	return nil
}

// KnowledgeAccess shares observed usage across authenticated clients. It
// retains only current counters; source contribution deltas make import retry
// safe without persisting source bodies or an import event history.
func KnowledgeAccess(ctx context.Context, store *storage.Store, project string, req KnowledgeAccessRequest) (*KnowledgeAccessResponse, error) {
	if store == nil || project == "" || project != projectid.NormalizeIdent(project) {
		return nil, ErrKnowledgeAccessRequest
	}
	if err := ValidateKnowledgeAccessRequest(req); err != nil {
		return nil, err
	}
	entry, err := store.Project(ctx, project)
	if err != nil {
		return nil, err
	}
	if entry == nil {
		return nil, ErrKnowledgeAccessProject
	}
	response := &KnowledgeAccessResponse{Resources: map[string]KnowledgeAccessValue{}}
	err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, uri := range req.Resources {
			if _, done := response.Resources[uri]; done {
				continue
			}
			value, found, err := tx.KnowledgeAccess(ctx, project, uri)
			if err != nil {
				return err
			}
			if req.Increment {
				if value.Count == math.MaxInt64 {
					return fmt.Errorf("knowledge access count overflow")
				}
				if !found {
					value.Count = 1
					err = tx.InsertKnowledgeAccess(ctx, project, uri, value)
				} else {
					_, err = tx.IncrementKnowledgeAccess(ctx, project, uri)
					value.Count++
				}
				if err != nil {
					return err
				}
			}
			response.Resources[uri] = KnowledgeAccessValue{value.Count, value.BaselineKnown}
		}
		for _, item := range req.Imports {
			value, found, err := tx.KnowledgeAccess(ctx, project, item.ResourceURI)
			if err != nil {
				return err
			}
			previous, _, err := tx.KnowledgeAccessImport(ctx, project, item.ResourceURI, item.SourceNamespace, item.SourceResourceID)
			if err != nil {
				return err
			}
			if item.AccessCount < previous {
				return ErrKnowledgeAccessContribution
			}
			delta := item.AccessCount - previous
			if value.Count > math.MaxInt64-delta {
				return fmt.Errorf("knowledge access count overflow")
			}
			value.Count += delta
			// Importing one source cannot establish that all historical sources
			// have been reconciled. Preserve the current baseline knowledge.
			if !found {
				err = tx.InsertKnowledgeAccess(ctx, project, item.ResourceURI, value)
			} else {
				_, err = tx.SetKnowledgeAccess(ctx, project, item.ResourceURI, value)
			}
			if err != nil {
				return err
			}
			if err := tx.UpsertKnowledgeAccessImport(ctx, project, item.ResourceURI, item.SourceNamespace, item.SourceResourceID, item.AccessCount); err != nil {
				return err
			}
			response.Resources[item.ResourceURI] = KnowledgeAccessValue{value.Count, value.BaselineKnown}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}
