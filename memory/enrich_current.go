package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"

	projectid "github.com/nitecon/amux/identity/project"
)

type EnrichItem struct {
	ID             string   `json:"id"`
	Action         string   `json:"action"`
	Fields         []string `json:"fields,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	ServerRevision int64    `json:"server_revision,omitempty"`
}
type EnrichResult struct {
	ProjectIdent string       `json:"project_ident"`
	DryRun       bool         `json:"dry_run"`
	Items        []EnrichItem `json:"items"`
}

// EnrichCurrent fills absent structural descriptors in verified current snapshots.
// An error returns completed and failed item receipts; writes are not retried.
func EnrichCurrent(ctx context.Context, gateway RecordTransport, project string, ids []string, apply bool) (*EnrichResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if gateway == nil || project == "" || project != projectid.NormalizeIdent(project) {
		return nil, fmt.Errorf("invalid enrichment scope")
	}
	selected := map[string]bool{}
	for _, id := range ids {
		if ValidateRecordID(id) != nil || selected[id] {
			return nil, fmt.Errorf("invalid or duplicate memory ID %q", id)
		}
		selected[id] = true
	}
	records, err := CurrentRecords(ctx, gateway, project)
	if err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		for _, record := range records {
			delete(selected, record.ID)
		}
		if len(selected) > 0 {
			return nil, ErrRecordNotFound
		}
	}
	wanted := map[string]bool{}
	for _, id := range ids {
		wanted[id] = true
	}
	result := &EnrichResult{ProjectIdent: project, DryRun: !apply, Items: []EnrichItem{}}
	for _, record := range records {
		if len(ids) > 0 && !wanted[record.ID] {
			continue
		}
		item := EnrichItem{ID: record.ID, ServerRevision: record.ServerRevision}
		hidden, err := importedSuperseded(record)
		if err != nil {
			item.Action = "error"
			item.Reason = err.Error()
			result.Items = append(result.Items, item)
			return result, err
		}
		if hidden {
			item.Action = "skipped"
			item.Reason = "superseded"
			result.Items = append(result.Items, item)
			continue
		}
		var root map[string]json.RawMessage
		if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || root == nil {
			item.Action = "skipped"
			item.Reason = "no verified current snapshot"
			result.Items = append(result.Items, item)
			continue
		}
		state, snapshot, handled, err := currentSnapshotFromProvenance(record, project, root)
		if err != nil {
			item.Action = "error"
			item.Reason = err.Error()
			result.Items = append(result.Items, item)
			return result, err
		}
		if !handled || snapshot == nil {
			item.Action = "skipped"
			item.Reason = "no verified current snapshot"
			result.Items = append(result.Items, item)
			continue
		}
		updated, fields, err := enrichSnapshot(snapshot, record.Content)
		if err != nil {
			item.Action = "error"
			item.Reason = err.Error()
			result.Items = append(result.Items, item)
			return result, err
		}
		item.Fields = fields
		if len(fields) == 0 {
			item.Action = "unchanged"
			result.Items = append(result.Items, item)
			continue
		}
		if state.SemanticRevision == math.MaxInt64 {
			err = fmt.Errorf("semantic revision overflow")
			item.Action = "error"
			item.Reason = err.Error()
			result.Items = append(result.Items, item)
			return result, err
		}
		state.SemanticRevision++
		state.SnapshotJSON = string(updated.Raw)
		sum := sha256.Sum256(updated.Raw)
		state.SemanticHash = fmt.Sprintf("%x", sum)
		envelope, err := LegacySnapshotEnvelope(updated, state.SemanticRevision)
		if err == nil {
			envelope, err = ProjectLegacyOKFEnvelope(envelope, project)
		}
		if err == nil {
			err = validateGatewayMemoryOKF(PushItem{OKF: envelope, ConceptHash: &state.SemanticHash})
		}
		if err != nil {
			item.Action = "error"
			item.Reason = err.Error()
			result.Items = append(result.Items, item)
			return result, err
		}
		root[currentSnapshotKey], err = json.Marshal(state)
		if err != nil {
			return result, err
		}
		provenance, err := json.Marshal(root)
		if err != nil || len(provenance) > OKFMaxEnvelopeBytes {
			return result, fmt.Errorf("structured memory provenance exceeds byte limit")
		}
		if !apply {
			item.Action = "would_enrich"
			result.Items = append(result.Items, item)
			continue
		}
		base := record.ServerRevision
		push := PushItem{GatewayMemoryID: &record.ID, BaseRevision: &base, ProjectIdent: &project, Content: &record.Content, MemoryType: &record.MemoryType, Tags: &record.Tags, ConceptHash: &state.SemanticHash, OKF: envelope, Provenance: provenance, ClientCreatedAt: record.ClientCreatedAt, ClientUpdatedAt: record.ClientUpdatedAt}
		written, err := pushCurrent(ctx, gateway, project, recordPushSource(record), push)
		if err != nil || written.Action != "updated" {
			if err == nil {
				err = fmt.Errorf("unexpected enrichment receipt %q", written.Action)
			}
			item.Action = "failed_or_uncertain"
			if errors.Is(err, ErrRecordConflict) {
				item.Action = "conflict"
			}
			item.Reason = err.Error()
			result.Items = append(result.Items, item)
			return result, err
		}
		item.Action = "enriched"
		item.ServerRevision = *written.ServerRevision
		result.Items = append(result.Items, item)
	}
	return result, nil
}

// appendEnrichObject retains unknown fields and their raw JSON values.
func appendEnrichObject(fields map[string]json.RawMessage, preferred []string) []byte {
	order := make([]string, 0, len(fields))
	seen := map[string]bool{}
	for _, key := range preferred {
		if _, ok := fields[key]; ok {
			order = append(order, key)
			seen[key] = true
		}
	}
	extra := []string{}
	for key := range fields {
		if !seen[key] {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	order = append(order, extra...)
	return appendLegacyOrderedObject(nil, fields, order)
}

func enrichSnapshot(snapshot *LegacySnapshot, body string) (*LegacySnapshot, []string, error) {
	fields := snapshot.Fields
	okf, err := legacyJSONObject(fields["okf"], "okf")
	if err != nil {
		return nil, nil, err
	}
	derived := deriveMemoryContent(body)
	filled := []string{}
	for _, entry := range []struct {
		name  string
		value *string
	}{{"title", derived.title}, {"description", derived.description}} {
		raw, ok := okf[entry.name]
		if !ok {
			return nil, nil, fmt.Errorf("missing OKF %s", entry.name)
		}
		if legacyJSONNull(raw) && entry.value != nil {
			okf[entry.name] = appendLegacyJSONString(nil, *entry.value)
			filled = append(filled, entry.name)
		}
	}
	var sources []json.RawMessage
	if err = json.Unmarshal(fields["sources"], &sources); err != nil || sources == nil {
		return nil, nil, fmt.Errorf("invalid snapshot sources")
	}
	known := map[string]bool{}
	var ordinal int64 = -1
	for _, raw := range sources {
		var source struct {
			Key     string `json:"source_key"`
			Ordinal int64  `json:"ordinal"`
		}
		if json.Unmarshal(raw, &source) != nil || source.Key == "" {
			return nil, nil, fmt.Errorf("invalid snapshot source")
		}
		known[source.Key] = true
		if source.Ordinal > ordinal {
			ordinal = source.Ordinal
		}
	}
	added := false
	for _, resource := range derived.sources {
		key := derivedMemorySourceKey(resource)
		if known[key] {
			continue
		}
		if ordinal == math.MaxInt64 {
			return nil, nil, fmt.Errorf("source ordinal overflow")
		}
		ordinal++
		known[key] = true
		added = true
		n := json.RawMessage("null")
		obj := map[string]json.RawMessage{"source_key": appendLegacyJSONString(nil, key), "ordinal": json.RawMessage(fmt.Sprint(ordinal)), "resource": appendLegacyJSONString(nil, resource), "title": n, "author": n, "usage_count": n, "usage_window_from": n, "usage_window_to": n, "last_modified": n, "metadata": json.RawMessage(`{"derived_by":"agent-memory/enrich@1"}`)}
		sources = append(sources, appendEnrichObject(obj, []string{"source_key", "ordinal", "resource", "title", "author", "usage_count", "usage_window_from", "usage_window_to", "last_modified", "metadata"}))
	}
	if added {
		filled = append(filled, "sources")
	}
	rawPresent := !legacyJSONNull(fields["content_raw"])
	if len(filled) == 0 {
		if !rawPresent {
			return snapshot, nil, nil
		}
		fields["content_raw"] = json.RawMessage("null")
		raw := appendEnrichObject(fields, legacySnapshotFieldOrder)
		sum := sha256.Sum256(raw)
		updated, err := ParseLegacySnapshot(raw, fmt.Sprintf("%x", sum))
		return updated, []string{"content_raw"}, err
	}
	extensions, err := legacyJSONObject(okf["extensions"], "okf.extensions")
	if err != nil {
		return nil, nil, err
	}
	const marker = "x-agent-memory-derived"
	prior := map[string]json.RawMessage{}
	if raw, ok := extensions[marker]; ok {
		prior, err = legacyJSONObject(raw, marker)
		if err != nil {
			return nil, nil, err
		}
	}
	names := []string{}
	if raw, ok := prior["fields"]; ok {
		if json.Unmarshal(raw, &names) != nil {
			return nil, nil, fmt.Errorf("invalid derived fields")
		}
	}
	set := map[string]bool{}
	for _, name := range names {
		set[name] = true
	}
	for _, name := range filled {
		set[name] = true
	}
	names = names[:0]
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	prior["by"] = appendLegacyJSONString(nil, "agent-memory/enrich@1")
	prior["fields"] = appendLegacyStringArray(nil, names)
	extensions[marker] = appendEnrichObject(prior, []string{"by", "fields"})
	okf["extensions"] = appendEnrichObject(extensions, nil)
	fields["okf"] = appendEnrichObject(okf, legacyOKFFieldOrder)
	fields["sources"], err = json.Marshal(sources)
	if err != nil {
		return nil, nil, err
	}
	if rawPresent {
		fields["content_raw"] = json.RawMessage("null")
		filled = append(filled, "content_raw")
	}
	raw := appendEnrichObject(fields, legacySnapshotFieldOrder)
	sum := sha256.Sum256(raw)
	updated, err := ParseLegacySnapshot(raw, fmt.Sprintf("%x", sum))
	return updated, filled, err
}
