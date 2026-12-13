package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/nitecon/amux/storage"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	goldmarktext "github.com/yuin/goldmark/text"
)

func putRaw(value any) (json.RawMessage, error) {
	raw, err := semanticJSON(value)
	return json.RawMessage(raw), err
}
func putOrdered(value map[string]any, order []string) (json.RawMessage, error) {
	fields := make(map[string]json.RawMessage, len(value))
	for key, field := range value {
		raw, err := putRaw(field)
		if err != nil {
			return nil, err
		}
		fields[key] = raw
	}
	return appendLegacyOrderedObject(nil, fields, order), nil
}
func putRawArray(values []json.RawMessage) json.RawMessage {
	out := []byte{'['}
	for i, value := range values {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, value...)
	}
	return append(out, ']')
}
func putExtras(value map[string]any, known ...string) map[string]any {
	result := map[string]any{}
	for k, v := range value {
		result[k] = v
	}
	for _, key := range known {
		delete(result, key)
	}
	return result
}
func projectOKFPut(snapshot *LegacySnapshot, concept *semanticConcept, records []storage.GatewayMemory, project string) (*LegacySnapshot, error) {
	if err := validateUpdateSnapshotShape(snapshot.Fields); err != nil {
		return nil, err
	}
	fields := make(map[string]json.RawMessage, len(snapshot.Fields))
	for k, v := range snapshot.Fields {
		fields[k] = bytes.Clone(v)
	}
	body := concept.fields["body"].(string)
	fields["content_raw"] = json.RawMessage("null")
	fields["body"] = appendLegacyJSONString(nil, body)
	var err error
	tags := concept.fields["tags"].([]any)
	if len(tags) == 0 {
		fields["tags"] = json.RawMessage("null")
	} else {
		fields["tags"], err = putRaw(tags)
		if err != nil {
			return nil, err
		}
	}
	meta, _ := concept.fields["x-agent-memory"].(map[string]any)
	typ, _ := meta["memory_type"].(string)
	if typ == "" {
		typ = "user"
	}
	fields["memory_type"] = appendLegacyJSONString(nil, typ)
	fields["superseded_by"] = json.RawMessage("null")
	oldOKF, err := legacyJSONObject(fields["okf"], "okf")
	if err != nil {
		return nil, err
	}
	identity, err := legacyJSONObject(oldOKF["x-agent-memory"], "identity")
	if err != nil {
		return nil, err
	}
	identity["memory_type"] = appendLegacyJSONString(nil, typ)
	generated, _ := concept.fields["generated"].(map[string]any)
	genBy, genAt := any(nil), any(nil)
	genExtras := map[string]any{}
	if generated != nil {
		genBy = generated["by"]
		genAt = generated["at"]
		genExtras = putExtras(generated, "by", "at")
	}
	agentExtras := map[string]any{}
	if meta != nil {
		agentExtras = putExtras(meta, "id", "revision", "memory_type", "project", "scope", "edges")
	}
	extras := map[string]any{"extensions": concept.fields["extensions"], "usage_window": concept.fields["usage_window"], "runtime": concept.fields["runtime"], "parameters": concept.fields["parameters"], "computation": concept.fields["computation"], "executor": concept.fields["executor"], "attester": concept.fields["attester"], "generated_extensions": genExtras, "agent_extensions": agentExtras}
	oldOKF["x-agent-memory"] = appendLegacyOrderedObject(nil, identity, legacyAgentMemoryFieldOrder)
	for key, value := range map[string]any{"type": concept.fields["type"], "title": concept.fields["title"], "description": concept.fields["description"], "resource": concept.fields["resource"], "status": concept.fields["status"], "stale_after": concept.fields["stale_after"], "generated_by": genBy, "generated_at": genAt, "extensions": extras} {
		oldOKF[key], err = putRaw(value)
		if err != nil {
			return nil, err
		}
	}
	fields["okf"] = appendLegacyOrderedObject(nil, oldOKF, legacyOKFFieldOrder)
	sources := []json.RawMessage{}
	sourceKeys := map[string]bool{}
	explicitKeys := map[string]bool{}
	for _, value := range concept.fields["sources"].([]any) {
		if key, ok := value.(map[string]any)["id"].(string); ok {
			explicitKeys[key] = true
		}
	}
	for i, value := range concept.fields["sources"].([]any) {
		source := value.(map[string]any)
		key, ok := source["id"].(string)
		// A generated key must not take an ID the document gives another source.
		for n := i; !ok; n++ {
			key = fmt.Sprintf("source-%d", n)
			ok = !explicitKeys[key] && !sourceKeys[key]
		}
		if sourceKeys[key] {
			return nil, fmt.Errorf("duplicate OKF source ID %q", key)
		}
		sourceKeys[key] = true
		window, _ := source["usage_window"].(map[string]any)
		entry := map[string]any{"source_key": key, "ordinal": int64(i), "resource": source["resource"], "title": source["title"], "author": source["author"], "usage_count": source["usage_count"], "usage_window_from": window["from"], "usage_window_to": window["to"], "last_modified": source["last_modified"], "metadata": putExtras(source, "id", "resource", "title", "author", "usage_count", "usage_window", "last_modified")}
		raw, e := putOrdered(entry, []string{"source_key", "ordinal", "resource", "title", "author", "usage_count", "usage_window_from", "usage_window_to", "last_modified", "metadata"})
		if e != nil {
			return nil, e
		}
		sources = append(sources, raw)
	}
	fields["sources"] = putRawArray(sources)
	verifies := []json.RawMessage{}
	for _, value := range concept.fields["verified"].([]any) {
		v := value.(map[string]any)
		entry := map[string]any{"actor": v["by"], "verified_at": v["at"], "verification_kind": nil, "metadata": putExtras(v, "by", "at")}
		raw, e := putOrdered(entry, []string{"actor", "verified_at", "verification_kind", "metadata"})
		if e != nil {
			return nil, e
		}
		verifies = append(verifies, raw)
	}
	// The pinned snapshot query orders verification rows by time. Equal-time
	// rows have random source IDs and therefore no stable cross-run order.
	sort.SliceStable(verifies, func(i, j int) bool {
		var a, b struct {
			At string `json:"verified_at"`
		}
		_ = json.Unmarshal(verifies[i], &a)
		_ = json.Unmarshal(verifies[j], &b)
		return a.At < b.At
	})
	fields["verifications"] = putRawArray(verifies)
	edges, err := putRelationships(fields["relationships"], concept, records, project)
	if err != nil {
		return nil, err
	}
	fields["relationships"] = edges
	raw := appendLegacyOrderedObject(nil, fields, legacySnapshotFieldOrder)
	sum := sha256.Sum256(raw)
	return ParseLegacySnapshot(raw, fmt.Sprintf("%x", sum))
}

func putRelationships(previous json.RawMessage, concept *semanticConcept, records []storage.GatewayMemory, project string) (json.RawMessage, error) {
	var old []json.RawMessage
	if err := json.Unmarshal(previous, &old); err != nil {
		return nil, err
	}
	edges := []json.RawMessage{}
	for _, raw := range old {
		var row struct {
			Producer string `json:"producer"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, err
		}
		if row.Producer != "okf-document" && row.Producer != "okf-markdown" && row.Producer != "okf-sources" {
			edges = append(edges, raw)
		}
	}
	known := map[string]string{}
	add := func(key, id string) {
		if key == "" {
			return
		}
		if previous, exists := known[key]; exists && previous != id {
			known[key] = ""
		} else if !exists {
			known[key] = id
		}
	}
	for _, record := range records {
		add(record.ID, record.ID)
		var root map[string]json.RawMessage
		if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) == nil && root != nil {
			state, snapshot, handled, err := currentSnapshotFromProvenance(record, project, root)
			if err == nil && handled && snapshot != nil {
				add(state.SourceID, record.ID)
			}
		}
	}
	resolve := func(ref string) any {
		reference := strings.SplitN(strings.SplitN(ref, "#", 2)[0], "?", 2)[0]
		candidate := ""
		if path, ok := strings.CutPrefix(reference, "/memories/"); ok {
			candidate = strings.TrimSuffix(path, ".md")
			if candidate == path {
				candidate = ""
			}
		} else if path, ok := strings.CutPrefix(reference, "../memories/"); ok {
			candidate = strings.TrimSuffix(path, ".md")
			if candidate == path {
				candidate = ""
			}
		} else if strings.HasPrefix(reference, "memory://") {
			parts := strings.Split(strings.TrimRight(reference, "/"), "/")
			candidate = parts[len(parts)-1]
			prefix := "memory://project/" + project + "/"
			if project == GlobalScopeIdent {
				prefix = "memory://global/"
			}
			if reference != prefix+candidate {
				candidate = ""
			}
		} else if !strings.Contains(reference, "/") && strings.HasSuffix(reference, ".md") {
			candidate = strings.TrimSuffix(reference, ".md")
		}
		if id := known[candidate]; id != "" {
			return id
		}
		return nil
	}
	addEdge := func(ref, relation, confidence, producer string, ordinal int, metadata map[string]any) error {
		entry := map[string]any{"dst_memory_id": resolve(ref), "dst_ref": ref, "relation": relation, "confidence": confidence, "producer": producer, "ordinal": int64(ordinal), "metadata": metadata}
		raw, err := putOrdered(entry, []string{"dst_memory_id", "dst_ref", "relation", "confidence", "producer", "ordinal", "metadata"})
		if err == nil {
			edges = append(edges, raw)
		}
		return err
	}
	meta, _ := concept.fields["x-agent-memory"].(map[string]any)
	declared, _ := meta["edges"].([]any)
	for i, value := range declared {
		edge := value.(map[string]any)
		extra := putExtras(edge, "target", "relation", "confidence")
		producer := "okf-document"
		if value, ok := extra["x-agent-memory-producer"].(string); ok {
			producer = value
		}
		if producer != "okf-document" {
			continue
		}
		confidence := "asserted"
		if value, ok := edge["confidence"].(string); ok {
			confidence = value
		}
		if err := addEdge(edge["target"].(string), edge["relation"].(string), confidence, producer, i, extra); err != nil {
			return nil, err
		}
	}
	body := []byte(concept.fields["body"].(string))
	tree := goldmark.DefaultParser().Parse(goldmarktext.NewReader(body))
	ordinal := 0
	var visitErr error
	_ = ast.Walk(tree, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		var target, label string
		switch link := node.(type) {
		case *ast.Link:
			target = string(link.Destination)
			var b strings.Builder
			_ = ast.Walk(link, func(child ast.Node, in bool) (ast.WalkStatus, error) {
				if in {
					switch value := child.(type) {
					case *ast.Text:
						b.Write(value.Segment.Value(body))
					case *ast.String:
						b.Write(value.Value)
					}
				}
				return ast.WalkContinue, nil
			})
			label = b.String()
		case *ast.AutoLink:
			target = string(link.URL(body))
			label = string(link.Label(body))
		default:
			return ast.WalkContinue, nil
		}
		visitErr = addEdge(target, "links_to", "extracted", "okf-markdown", ordinal, map[string]any{"label": label})
		ordinal++
		if visitErr != nil {
			return ast.WalkStop, visitErr
		}
		return ast.WalkContinue, nil
	})
	if visitErr != nil {
		return nil, visitErr
	}
	for i, value := range concept.fields["sources"].([]any) {
		source := value.(map[string]any)
		if err := addEdge(source["resource"].(string), "cites", "asserted", "okf-sources", i, map[string]any{}); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(edges, func(i, j int) bool {
		a, b := legacyRelationshipOrder(edges[i]), legacyRelationshipOrder(edges[j])
		if a.relation != b.relation {
			return a.relation < b.relation
		}
		if a.dstRef != b.dstRef {
			return a.dstRef < b.dstRef
		}
		if a.producer != b.producer {
			return a.producer < b.producer
		}
		return a.ordinal < b.ordinal
	})
	return putRawArray(edges), nil
}
