package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/nitecon/amux/storage"
)

// LegacyImportTransport is the existing gateway import and non-counting pull surface.
type LegacyImportTransport interface {
	ImportCurrentMemories(context.Context, string, ImportCurrentRequest) (*ImportCurrentResponse, error)
	PullMemories(context.Context, string, PullRequest) (*PullResponse, error)
}

type LegacyImportBatchResult struct {
	ProjectIdent string                 `json:"project_ident"`
	Receipt      *ImportCurrentResponse `json:"receipt,omitempty"`
	Verified     bool                   `json:"verified"`
}

type LegacyImportApplyResult struct {
	Batches []LegacyImportBatchResult `json:"batches"`
}

// ApplyLegacyMemory submits each planned batch once and verifies its current
// records through pull. An error includes prior receipts, including an
// unverified receipt if one was received; transport failures are uncertain.
func ApplyLegacyMemory(ctx context.Context, gateway LegacyImportTransport, plan []LegacyImportBatch) (*LegacyImportApplyResult, error) {
	result := &LegacyImportApplyResult{Batches: []LegacyImportBatchResult{}}
	if gateway == nil {
		return result, fmt.Errorf("memory import gateway is required")
	}
	seen := make(map[string]string)
	for _, batch := range plan {
		result.Batches = append(result.Batches, LegacyImportBatchResult{ProjectIdent: batch.ProjectIdent})
		entry := &result.Batches[len(result.Batches)-1]
		receipt, err := gateway.ImportCurrentMemories(ctx, batch.ProjectIdent, batch.Request)
		if err != nil {
			return result, fmt.Errorf("memory import outcome uncertain for %s: %w", batch.ProjectIdent, err)
		}
		entry.Receipt = receipt
		if err := verifyImportReceipt(batch, receipt); err != nil {
			return result, err
		}
		for _, row := range receipt.Results {
			if previous, ok := seen[*row.GatewayID]; ok && previous != row.LegacyID {
				return result, fmt.Errorf("distinct source memories mapped to one gateway record")
			}
			seen[*row.GatewayID] = row.LegacyID
		}
		if err := verifyImportPull(ctx, gateway, batch, receipt); err != nil {
			return result, err
		}
		entry.Verified = true
	}
	return result, nil
}

func verifyImportReceipt(batch LegacyImportBatch, receipt *ImportCurrentResponse) error {
	if receipt == nil || receipt.ProjectIdent != batch.ProjectIdent || len(receipt.Results) != len(batch.Request.Memories) {
		return fmt.Errorf("memory import receipt does not match plan")
	}
	for i, item := range batch.Request.Memories {
		row := receipt.Results[i]
		if row.LegacyID != item.LegacyID {
			return fmt.Errorf("memory import receipt has wrong source ID")
		}
		switch row.Action {
		case "created", "mapped", "unchanged":
			if row.GatewayID == nil || ValidateRecordID(*row.GatewayID) != nil || row.ServerRevision == nil || *row.ServerRevision < 1 || *row.ServerRevision > receipt.ServerRevision {
				return fmt.Errorf("memory import receipt is incomplete")
			}
			if item.GatewayID != nil && *item.GatewayID != *row.GatewayID {
				return fmt.Errorf("memory import receipt changed explicit mapping")
			}
		case "conflict", "rejected":
			return fmt.Errorf("memory import %s: %s", row.Action, row.LegacyID)
		default:
			return fmt.Errorf("memory import receipt has invalid action")
		}
	}
	return nil
}

func verifyImportPull(ctx context.Context, gateway LegacyImportTransport, batch LegacyImportBatch, receipt *ImportCurrentResponse) error {
	expected := make(map[string]int, len(receipt.Results))
	var first, last int64
	for i, row := range receipt.Results {
		id, revision := *row.GatewayID, *row.ServerRevision
		if _, exists := expected[id]; exists {
			return fmt.Errorf("distinct source memories mapped to one gateway record")
		}
		expected[id] = i
		if first == 0 || revision < first {
			first = revision
		}
		if revision > last {
			last = revision
		}
	}
	if len(expected) == 0 {
		return nil
	}
	since := first - 1
	pageSize := uint64(1)
	var scopeRevision int64
	firstPage := true
	for len(expected) > 0 {
		page, err := gateway.PullMemories(ctx, batch.ProjectIdent, PullRequest{SinceRevision: &since, PageSize: &pageSize, IncludeTombstones: true})
		if err != nil {
			return fmt.Errorf("verify imported memories: %w", err)
		}
		if page == nil || page.ProjectIdent != batch.ProjectIdent || page.SinceRevision != since || page.NextSinceRevision < since {
			return fmt.Errorf("invalid memory verification page")
		}
		if firstPage {
			scopeRevision = page.ServerRevision
			firstPage = false
		} else if page.ServerRevision != scopeRevision {
			return fmt.Errorf("memory scope changed during import verification")
		}
		for _, record := range page.Memories {
			i, ok := expected[record.ID]
			if !ok {
				continue
			}
			if err := verifyImportedRecord(batch, batch.Request.Memories[i], receipt.Results[i], record); err != nil {
				return err
			}
			delete(expected, record.ID)
		}
		for _, tombstone := range page.Tombstones {
			if _, ok := expected[tombstone.GatewayMemoryID]; ok {
				return fmt.Errorf("imported memory was deleted during verification")
			}
		}
		if len(expected) == 0 {
			return nil
		}
		if !page.HasMore || page.NextSinceRevision <= since || page.NextSinceRevision >= last {
			return fmt.Errorf("imported memory missing or changed during verification")
		}
		since = page.NextSinceRevision
	}
	return nil
}

func verifyImportedRecord(batch LegacyImportBatch, item ImportCurrentItem, receipt ImportCurrentResult, record storage.GatewayMemory) error {
	if record.ID != *receipt.GatewayID || record.ProjectIdent != batch.ProjectIdent || record.ServerRevision != *receipt.ServerRevision || record.TombstonedAt != nil || record.Tombstone || record.Content != item.Content || record.ContentHash != memoryHash(item.Content) || record.MemoryType != item.MemoryType || !reflect.DeepEqual(record.Tags, cleanGatewayMemoryTags(item.Tags)) || !reflect.DeepEqual(record.ClientCreatedAt, item.CreatedAt) || !reflect.DeepEqual(record.ClientUpdatedAt, item.UpdatedAt) {
		return fmt.Errorf("imported memory differs from planned current record")
	}
	if item.SnapshotJSON == "" {
		if len(record.OKF) != 0 || record.ConceptHash != nil {
			return fmt.Errorf("plain imported memory has unexpected OKF")
		}
	} else {
		if record.ConceptHash == nil || *record.ConceptHash != item.SemanticHash {
			return fmt.Errorf("imported memory semantic hash differs")
		}
		snapshot, err := ParseLegacySnapshot([]byte(item.SnapshotJSON), item.SemanticHash)
		if err != nil {
			return err
		}
		envelope, err := LegacySnapshotEnvelope(snapshot, item.SourceRevision)
		if err != nil {
			return err
		}
		envelope, err = ProjectLegacyOKFEnvelope(envelope, batch.ProjectIdent)
		if err != nil {
			return err
		}
		if !memoryOKFMatches(PushItem{OKF: envelope}, record) {
			return fmt.Errorf("imported memory OKF differs")
		}
	}
	raw, err := json.Marshal(record.Provenance)
	if err != nil {
		return err
	}
	var root map[string]json.RawMessage
	var provenance importProvenance
	if json.Unmarshal(raw, &root) != nil || json.Unmarshal(root[importProvenanceKey], &provenance) != nil || provenance.Kind != "agent-memory-import-v1" {
		return fmt.Errorf("imported memory source provenance missing")
	}
	stamp, ok := provenance.Sources[batch.Request.SourceNamespace+":"+item.LegacyID]
	if !ok || stamp.LegacyID != item.LegacyID || stamp.SourceSHA256 != batch.Request.SourceSHA256 || stamp.SnapshotJSON != item.SnapshotJSON || stamp.SemanticHash != item.SemanticHash || stamp.SourceRevision != item.SourceRevision || stamp.Revision != record.ServerRevision || !sameAppliedMetadata(stamp.Metadata, item.SourceMetadata) || !reflect.DeepEqual(stamp.CreatedAt, item.CreatedAt) || !reflect.DeepEqual(stamp.UpdatedAt, item.UpdatedAt) || !reflect.DeepEqual(stamp.AccessCount, item.AccessCount) {
		return fmt.Errorf("imported memory source provenance differs")
	}
	return nil
}

func sameAppliedMetadata(a, b []byte) bool {
	x, err := decodeImportJSON(a)
	if err != nil {
		return false
	}
	y, err := decodeImportJSON(b)
	return err == nil && reflect.DeepEqual(x, y)
}
