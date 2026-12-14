package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

type knowledgeCardDetails struct {
	description, staleAfter *string
	tags                    []string
	verificationCount       int
	sourceLocation          string
	historicalAccess        *int64
}

func importedSnapshotResource(item ImportedKnowledgeResource) (KnowledgeResource, error) {
	row, err := importedKnowledgeRow(item.data.Tables["resources"], "id", item.SourceID)
	if err != nil {
		return KnowledgeResource{}, err
	}
	namespace, err := importedText(row, "namespace")
	if err != nil {
		return KnowledgeResource{}, err
	}
	authority, err := importedText(row, "authority")
	if err != nil {
		return KnowledgeResource{}, err
	}
	origin, err := importedText(row, "origin_kind")
	if err != nil {
		return KnowledgeResource{}, err
	}
	originID, err := importedText(row, "origin_id")
	if err != nil {
		return KnowledgeResource{}, err
	}
	return KnowledgeResource{URI: item.URI, ExternalID: item.ExternalID, Namespace: namespace, Kind: item.Kind, Title: item.Title, Status: item.Status, Authority: authority, OriginKind: origin, OriginID: originID, Body: string(item.Body), Aliases: append([]string(nil), item.Aliases...), Metadata: append(json.RawMessage(nil), item.Metadata...), HasDocument: item.CurrentVersion != nil}, nil
}

func cardMetadata(item *KnowledgeResource) (knowledgeCardDetails, error) {
	var result knowledgeCardDetails
	if item.Document != nil {
		doc := item.Document
		result.description, result.staleAfter = doc.Description, doc.StaleAfter
		result.tags = append(result.tags, doc.Tags...)
		meta := doc.Document.Metadata
		verifiers, err := knowledgeVerifiers(*doc)
		if err != nil {
			return result, err
		}
		result.verificationCount = len(verifiers)
		if ext := knowledgeValue(meta, "x-agent-tools"); ext != nil && ext.Kind == yaml.MappingNode {
			if path, ok := knowledgeString(ext, "path"); ok {
				result.sourceLocation = path
				if node := knowledgeValue(ext, "start_line"); node != nil && node.Tag == "!!int" {
					if start, err := strconv.ParseUint(node.Value, 10, 64); err == nil {
						result.sourceLocation += fmt.Sprintf(":%d", start)
						if endNode := knowledgeValue(ext, "end_line"); endNode != nil && endNode.Tag == "!!int" {
							if end, err := strconv.ParseUint(endNode.Value, 10, 64); err == nil {
								result.sourceLocation += fmt.Sprintf("-%d", end)
							}
						}
					}
				}
			}
		}
	}
	if len(item.Metadata) > 0 {
		data, err := knowledgeResourceData(item.Metadata)
		if err != nil {
			return result, err
		}
		table := data.Tables["resources"]
		if len(table.Rows) != 1 {
			return result, fmt.Errorf("invalid imported resource metadata")
		}
		row, err := importedCells(table, table.Rows[0])
		if err != nil {
			return result, err
		}
		optional := func(name string) *string {
			cell, ok := row[name]
			if !ok || cell.Type != "text" {
				return nil
			}
			value, ok := cell.Value.(string)
			if !ok {
				return nil
			}
			return &value
		}
		if !item.currentActor && !item.currentExternal {
			result.description, result.staleAfter = optional("description"), optional("stale_after")
		}
		if raw := optional("metadata_json"); raw != nil && !item.currentActor && !item.currentExternal {
			var meta map[string]json.RawMessage
			if json.Unmarshal([]byte(*raw), &meta) == nil {
				if ext, ok := meta["x-agent-tools"]; ok {
					var nested map[string]json.RawMessage
					_ = json.Unmarshal(ext, &nested)
					meta = nested
				}
				var path string
				if rawPath := meta["path"]; len(rawPath) > 0 && rawPath[0] == '"' && json.Unmarshal(rawPath, &path) == nil {
					result.sourceLocation = path
					var start uint64
					if rawStart := meta["start_line"]; len(rawStart) > 0 && string(rawStart) != "null" && json.Unmarshal(rawStart, &start) == nil {
						result.sourceLocation += fmt.Sprintf(":%d", start)
						var end uint64
						if rawEnd := meta["end_line"]; len(rawEnd) > 0 && string(rawEnd) != "null" && json.Unmarshal(rawEnd, &end) == nil {
							result.sourceLocation += fmt.Sprintf("-%d", end)
						}
					}
				}
			}
		}
		result.verificationCount = len(data.Tables["verifications"].Rows)
		for _, cells := range data.Tables["tags"].Rows {
			row, err := importedCells(data.Tables["tags"], cells)
			if err != nil {
				return result, err
			}
			tag, err := importedText(row, "tag")
			if err != nil {
				return result, err
			}
			result.tags = append(result.tags, tag)
		}
		if accesses, ok := data.Tables["resource_access"]; ok {
			var total int64
			for _, cells := range accesses.Rows {
				row, err := importedCells(accesses, cells)
				if err != nil {
					return result, err
				}
				n, err := importedNullableInt(row, "access_count")
				if err != nil || n == nil || *n < 0 || total > int64(^uint64(0)>>1)-*n {
					return result, fmt.Errorf("invalid imported access count")
				}
				total += *n
			}
			result.historicalAccess = &total
		}
	}
	if item.currentExternal {
		result.description, result.staleAfter, result.sourceLocation = nil, nil, ""
	}
	sort.Strings(result.tags)
	if len(result.tags) > 1 {
		unique := result.tags[:1]
		for _, tag := range result.tags[1:] {
			if tag != unique[len(unique)-1] {
				unique = append(unique, tag)
			}
		}
		result.tags = unique
	}
	return result, nil
}

func cardBody(body, title string) string {
	var out strings.Builder
	skipping := false
	for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "## ") {
			heading := strings.TrimSpace(strings.TrimPrefix(line, "## "))
			skipping = heading == "Relationships" || heading == "Exported symbols"
		} else if strings.HasPrefix(line, "# ") {
			skipping = false
		}
		if !skipping {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	body = out.String()
	trimmed := strings.TrimLeftFunc(body, unicode.IsSpace)
	if rest, ok := strings.CutPrefix(trimmed, "# "); ok {
		first, remainder, _ := strings.Cut(rest, "\n")
		if strings.TrimSpace(first) == title {
			body = strings.TrimLeft(remainder, "\n")
		}
	}
	return strings.TrimRightFunc(body, unicode.IsSpace)
}

func cardStripFrontmatter(document string) string {
	rest, ok := strings.CutPrefix(document, "---\n")
	if !ok {
		rest, ok = strings.CutPrefix(document, "---\r\n")
	}
	if !ok {
		return document
	}
	for _, line := range strings.SplitAfter(rest, "\n") {
		if strings.TrimRight(line, "\r\n") == "---" {
			return rest[len(line):]
		}
		rest = strings.TrimPrefix(rest, line)
	}
	return document
}

func (snapshot *KnowledgeSnapshot) renderCard(ctx context.Context, item *KnowledgeResource, access *KnowledgeAccessValue, asJSON bool) (string, error) {
	details, err := cardMetadata(item)
	if err != nil {
		return "", err
	}
	if asJSON {
		return snapshot.renderCardJSON(ctx, item, details, access)
	}
	lifecycle := item.Status
	if details.staleAfter != nil {
		lifecycle += fmt.Sprintf(" (stale after %s)", *details.staleAfter)
	}
	trust := "unverified"
	if details.verificationCount > 0 {
		trust = fmt.Sprintf("verified (%d)", details.verificationCount)
	}
	accessLabel := "unavailable"
	if access != nil {
		accessLabel = fmt.Sprintf("%d", access.AccessCount)
		if !access.BaselineKnown {
			accessLabel += " (baseline unknown)"
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "# %s\nuri: %s\nkind: %s · authority: %s · lifecycle: %s · trust: %s · accesses: %s", item.Title, item.URI, item.Kind, item.Authority, lifecycle, trust, accessLabel)
	if details.historicalAccess != nil {
		fmt.Fprintf(&out, " · imported accesses: %d", *details.historicalAccess)
	}
	fmt.Fprintf(&out, "\norigin: %s:%s", item.OriginKind, item.OriginID)
	if details.sourceLocation != "" {
		fmt.Fprintf(&out, " · source: %s", details.sourceLocation)
	}
	if len(details.tags) > 0 {
		fmt.Fprintf(&out, " · tags: %s", strings.Join(details.tags, ", "))
	}
	out.WriteByte('\n')
	if details.description != nil && strings.TrimSpace(*details.description) != "" {
		fmt.Fprintf(&out, "\n%s\n", strings.TrimSpace(*details.description))
	}
	if item.HasDocument {
		document, err := snapshot.Document(item.URI)
		if err != nil {
			return "", err
		}
		if body := cardBody(cardStripFrontmatter(document), item.Title); strings.TrimSpace(body) != "" {
			fmt.Fprintf(&out, "\n%s\n", body)
		}
	}
	if snapshot.graph == nil {
		return out.String(), nil
	}
	edges, err := snapshot.graph.traverse(ctx, item.URI, "", "both", 1, 100)
	if err != nil {
		return "", err
	}
	titles := make(map[string]string, len(snapshot.Resources))
	for _, resource := range snapshot.Resources {
		titles[resource.URI] = resource.Title
	}
	type key struct{ relation, direction string }
	groups := map[key][]string{}
	unresolved := 0
	for _, entry := range edges {
		edge := entry.edge
		other := edge.target
		if entry.direction == "in" {
			other = edge.source
		}
		title := titles[other]
		if title == "" {
			unresolved++
			continue
		}
		k := key{edge.kind, entry.direction}
		seen := false
		for _, prior := range groups[k] {
			if prior == title {
				seen = true
				break
			}
		}
		if !seen {
			groups[k] = append(groups[k], title)
		}
	}
	keys := make([]key, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].relation != keys[j].relation {
			return keys[i].relation < keys[j].relation
		}
		return keys[i].direction < keys[j].direction
	})
	if len(keys) > 0 || unresolved > 0 {
		out.WriteString("\n## Relationships\n")
		for _, k := range keys {
			arrow := "→"
			if k.direction == "in" {
				arrow = "←"
			}
			items := groups[k]
			fmt.Fprintf(&out, "- %s %s %s", k.relation, arrow, strings.Join(items[:min(len(items), 8)], ", "))
			if len(items) > 8 {
				fmt.Fprintf(&out, " (+%d more)", len(items)-8)
			}
			out.WriteByte('\n')
		}
		if unresolved > 0 {
			fmt.Fprintf(&out, "(%d unresolved references omitted)\n", unresolved)
		}
	}
	return out.String(), nil
}

// renderCardJSON emits the full resource, every direct edge and the access
// count, for callers that parse the card instead of reading it.
func (snapshot *KnowledgeSnapshot) renderCardJSON(ctx context.Context, item *KnowledgeResource, details knowledgeCardDetails, access *KnowledgeAccessValue) (string, error) {
	type jsonEdge struct {
		Relation   string `json:"relation"`
		Direction  string `json:"direction"`
		Source     string `json:"source"`
		Target     string `json:"target"`
		Confidence string `json:"confidence"`
		File       string `json:"file,omitempty"`
		Line       int    `json:"line,omitempty"`
	}
	type jsonResource struct {
		URI               string   `json:"uri"`
		ExternalID        string   `json:"external_id"`
		Namespace         string   `json:"namespace"`
		Kind              string   `json:"kind"`
		Title             string   `json:"title"`
		Status            string   `json:"status"`
		Authority         string   `json:"authority"`
		OriginKind        string   `json:"origin_kind"`
		OriginID          string   `json:"origin_id"`
		Description       *string  `json:"description"`
		StaleAfter        *string  `json:"stale_after"`
		Tags              []string `json:"tags"`
		VerificationCount int      `json:"verification_count"`
		Source            string   `json:"source,omitempty"`
		Aliases           []string `json:"aliases"`
		Document          *string  `json:"document"`
	}
	resource := jsonResource{URI: item.URI, ExternalID: item.ExternalID, Namespace: item.Namespace, Kind: item.Kind, Title: item.Title, Status: item.Status, Authority: item.Authority, OriginKind: item.OriginKind, OriginID: item.OriginID, Description: details.description, StaleAfter: details.staleAfter, Tags: append([]string{}, details.tags...), VerificationCount: details.verificationCount, Source: details.sourceLocation, Aliases: append([]string{}, item.Aliases...)}
	if item.HasDocument {
		document, err := snapshot.Document(item.URI)
		if err != nil {
			return "", err
		}
		resource.Document = &document
	}
	relationships := []jsonEdge{}
	if snapshot.graph != nil {
		edges, err := snapshot.graph.traverse(ctx, item.URI, "", "both", 1, 100)
		if err != nil {
			return "", err
		}
		for _, entry := range edges {
			edge := entry.edge
			target := edge.target
			if target == "" {
				target = edge.rawTarget
			}
			relationships = append(relationships, jsonEdge{Relation: edge.kind, Direction: entry.direction, Source: edge.source, Target: target, Confidence: edge.confidence, File: edge.file, Line: edge.line})
		}
	}
	output, err := json.MarshalIndent(struct {
		Resource         jsonResource          `json:"resource"`
		Relationships    []jsonEdge            `json:"relationships"`
		Accesses         *KnowledgeAccessValue `json:"accesses"`
		ImportedAccesses *int64                `json:"imported_accesses,omitempty"`
	}{resource, relationships, access, details.historicalAccess}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(output) + "\n", nil
}
