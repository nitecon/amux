package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/nitecon/amux/storage"
)

var ErrGraphAmbiguousAlias = errors.New("ambiguous current graph alias")

// projectCurrentGraphEdges parses one authorized current-row projection for
// both graph rendering and retrieval expansion. Only verified snapshot IDs
// resolve; arbitrary OKF references remain opaque and unresolved.
func projectCurrentGraphEdges(ctx context.Context, records []storage.GatewayMemory) ([]GraphEdge, error) {
	ordered := append([]storage.GatewayMemory(nil), records...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	mapped := make(map[string]string, len(ordered)*2)
	for _, record := range ordered {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if old, exists := mapped[record.ID]; exists && old != record.ID {
			return nil, fmt.Errorf("duplicate current memory identity %q", record.ID)
		}
		mapped[record.ID] = record.ID
	}
	type source struct {
		record   storage.GatewayMemory
		raw      json.RawMessage
		verified bool
	}
	sources := make([]source, 0, len(ordered))
	for _, record := range ordered {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var provenance map[string]json.RawMessage
		_ = json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &provenance)
		state, snapshot, handled, err := currentSnapshotFromProvenance(record, record.ProjectIdent, provenance)
		if err != nil {
			return nil, err
		}
		if handled {
			if previous, exists := mapped[state.SourceID]; exists && previous != record.ID {
				return nil, fmt.Errorf("%w: duplicate current source memory identity %q", ErrGraphAmbiguousAlias, state.SourceID)
			}
			mapped[state.SourceID] = record.ID
			sources = append(sources, source{record: record, raw: snapshot.Fields["relationships"], verified: true})
			continue
		}
		// A stored document that is absent or no longer readable (legacy pushes
		// accepted OKF that current validation rejects) contributes no edges;
		// it must not disable the projection for every other record.
		document, err := currentRecordOKFDocument(record)
		if err != nil {
			continue
		}
		concept, err := semanticParseConcept(document)
		if err != nil {
			continue
		}
		extensions, _ := concept.fields["x-agent-memory"].(map[string]any)
		raw, err := json.Marshal(extensions["edges"])
		if err != nil {
			return nil, err
		}
		sources = append(sources, source{record: record, raw: raw})
	}
	type rawEdge struct {
		Destination    *string `json:"dst_memory_id"`
		Reference      string  `json:"dst_ref"`
		Target         string  `json:"target"`
		Relation       string  `json:"relation"`
		Producer       string  `json:"producer"`
		SourceProducer string  `json:"x-agent-memory-producer"`
		Ordinal        *int64  `json:"ordinal"`
	}
	var edges []GraphEdge
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var items []rawEdge
		if err := json.Unmarshal(source.raw, &items); err != nil {
			return nil, fmt.Errorf("invalid current relationships: %w", err)
		}
		for index, item := range items {
			if item.Producer == "" {
				item.Producer = item.SourceProducer
			}
			reference := item.Reference
			if reference == "" {
				reference = item.Target
			}
			edge := GraphEdge{
				ID:       fmt.Sprintf("%s/%08d", source.record.ID, index),
				SourceID: source.record.ID, Reference: reference, Relation: item.Relation,
				Producer: item.Producer, Ordinal: item.Ordinal, order: index,
			}
			if source.verified && item.Destination != nil {
				if target, exists := mapped[*item.Destination]; exists {
					edge.TargetID = &target
				}
			}
			edges = append(edges, edge)
		}
	}
	return edges, nil
}
