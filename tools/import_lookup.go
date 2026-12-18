package tools

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/nitecon/amux/storage"
)

type knowledgeGitMarker struct {
	SourceNamespace    string         `json:"source_namespace"`
	SourceProject      string         `json:"source_project"`
	DestinationProject string         `json:"destination_project"`
	SourceSHA256       string         `json:"source_sha256"`
	Excluded           map[string]int `json:"excluded"`
	Step               int            `json:"step"`
	Total              int            `json:"total"`
	Complete           bool           `json:"complete"`
}
type knowledgeGitCell struct {
	Type  string `json:"type"`
	Value any    `json:"value"`
}
type knowledgeGitTable struct {
	Columns []string             `json:"columns"`
	Rows    [][]knowledgeGitCell `json:"rows"`
}
type knowledgeGitResource struct {
	ActiveVersion *int64                       `json:"active_version_id"`
	Tables        map[string]knowledgeGitTable `json:"tables"`
	References    map[string]string            `json:"references"`
}

// ImportedKnowledgeResource retains the source identity, current version and
// original typed metadata. A nil CurrentVersion is a retained inactive row.
type ImportedKnowledgeResource struct {
	SourceID                             int64
	URI, ExternalID, Title, Kind, Status string
	CurrentVersion                       *int64
	Body                                 []byte
	Aliases                              []string
	Metadata                             json.RawMessage
	data                                 knowledgeGitResource
}

// ImportedKnowledge is a checkout-local current view of one completed import.
type ImportedKnowledge struct {
	SourceNamespace, SourceProject, DestinationProject string
	Resources                                          []ImportedKnowledgeResource
}

// LoadImportedKnowledge reads only the explicitly selected import directory.
// Incomplete imports and project mismatches are rejected; inactive resources
// remain available for lookup and graph references without a current document.
func LoadImportedKnowledge(ctx context.Context, checkout, directory, project string) (*ImportedKnowledge, error) {
	return loadImportedKnowledge(ctx, checkout, directory, project, false)
}

// LoadLocalImportedKnowledge uses the verified manifest's recorded scope only
// for this checkout-local view; it does not establish gateway authority.
func LoadLocalImportedKnowledge(ctx context.Context, checkout, directory string) (*ImportedKnowledge, error) {
	return loadImportedKnowledge(ctx, checkout, directory, "", true)
}

func loadImportedKnowledge(ctx context.Context, checkout, directory, project string, local bool) (*ImportedKnowledge, error) {
	directory = filepath.FromSlash(directory)
	if filepath.IsAbs(directory) || directory == "" || filepath.Clean(directory) != directory || directory == "." || directory == ".." || strings.HasPrefix(directory, ".."+string(filepath.Separator)) {
		return nil, errors.New("knowledge import directory must be a clean relative path")
	}
	root, err := filepath.Abs(checkout)
	if err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	checkPath := func(relative string) error {
		current := root
		for _, part := range strings.Split(relative, string(filepath.Separator)) {
			if strings.EqualFold(part, ".git") {
				return errors.New("knowledge import cannot access .git")
			}
			current = filepath.Join(current, part)
			info, err := os.Lstat(current)
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return errors.New("knowledge import contains a symlink")
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				return errors.New("knowledge import contains a non-regular file")
			}
		}
		return nil
	}
	read := func(relative string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := filepath.Join(directory, relative)
		if err := checkPath(name); err != nil {
			return nil, err
		}
		return storage.ReadKnowledgeImportFile(root, name)
	}
	manifest, err := read("manifest.json")
	if err != nil {
		return nil, err
	}
	var marker knowledgeGitMarker
	if err := json.Unmarshal(manifest, &marker); err != nil || !marker.Complete || marker.Total < 1 || marker.Step != marker.Total || strings.TrimSpace(marker.DestinationProject) == "" || (!local && (strings.TrimSpace(project) == "" || marker.DestinationProject != project)) || marker.SourceNamespace == "" || len(marker.SourceSHA256) != 64 {
		return nil, errors.New("knowledge import manifest is incomplete or does not match the selected project")
	}
	if _, err := hex.DecodeString(marker.SourceSHA256); err != nil {
		return nil, errors.New("knowledge import manifest has invalid source fingerprint")
	}
	result := &ImportedKnowledge{SourceNamespace: marker.SourceNamespace, SourceProject: marker.SourceProject, DestinationProject: marker.DestinationProject}
	resourceDir := filepath.Join(directory, "resources")
	if err := checkPath(resourceDir); err != nil {
		if errors.Is(err, os.ErrNotExist) && marker.Total == 1 {
			return result, nil
		}
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(root, resourceDir))
	if err != nil {
		return nil, err
	}
	seenURI := make(map[string]bool)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id, err := strconv.ParseInt(entry.Name(), 10, 64)
		if err != nil || strconv.FormatInt(id, 10) != entry.Name() || !entry.IsDir() {
			return nil, fmt.Errorf("invalid imported resource directory %q", entry.Name())
		}
		base := filepath.Join("resources", entry.Name())
		raw, err := read(filepath.Join(base, "current.json"))
		if err != nil {
			return nil, err
		}
		var data knowledgeGitResource
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&data); err != nil {
			return nil, fmt.Errorf("decode imported resource %d: %w", id, err)
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return nil, fmt.Errorf("imported resource %d has trailing metadata", id)
		}
		if len(data.Tables["resources"].Rows) != 1 {
			return nil, errors.New("imported metadata must contain one resource")
		}
		resource, err := importedKnowledgeRow(data.Tables["resources"], "id", id)
		if err != nil {
			return nil, err
		}
		uri, err := importedText(resource, "canonical_uri")
		if err != nil {
			return nil, err
		}
		if seenURI[uri] {
			return nil, fmt.Errorf("duplicate imported URI %q", uri)
		}
		seenURI[uri] = true
		external, err := importedText(resource, "external_id")
		if err != nil {
			return nil, err
		}
		title, err := importedText(resource, "title")
		if err != nil {
			return nil, err
		}
		kind, err := importedText(resource, "kind")
		if err != nil {
			return nil, err
		}
		status, err := importedText(resource, "status")
		if err != nil {
			return nil, err
		}
		sourceProject, err := importedText(resource, "project_id")
		if err != nil || sourceProject != marker.SourceProject {
			return nil, errors.New("imported resource has a different source project")
		}
		current, err := importedNullableInt(resource, "current_version_id")
		if err != nil {
			return nil, err
		}
		if (current == nil) != (data.ActiveVersion == nil) || current != nil && *current != *data.ActiveVersion {
			return nil, fmt.Errorf("imported resource %d has inconsistent current version", id)
		}
		item := ImportedKnowledgeResource{SourceID: id, URI: uri, ExternalID: external, Title: title, Kind: kind, Status: status, CurrentVersion: current, Metadata: append(json.RawMessage(nil), raw...), data: data}
		aliases := data.Tables["resource_aliases"]
		for _, cells := range aliases.Rows {
			row, err := importedCells(aliases, cells)
			if err != nil {
				return nil, err
			}
			owner, err := importedNullableInt(row, "resource_id")
			if err != nil || owner == nil || *owner != id {
				return nil, errors.New("imported alias has a different owner")
			}
			alias, err := importedText(row, "alias_uri")
			if err != nil {
				return nil, err
			}
			item.Aliases = append(item.Aliases, alias)
		}
		if current != nil {
			if len(data.Tables["resource_versions"].Rows) != 1 {
				return nil, errors.New("imported current version is not unique")
			}
			version, err := importedKnowledgeRow(data.Tables["resource_versions"], "id", *current)
			if err != nil {
				return nil, err
			}
			owner, err := importedNullableInt(version, "resource_id")
			if err != nil || owner == nil || *owner != id {
				return nil, errors.New("imported version has a different resource owner")
			}
			body, err := importedBytes(version, "body")
			if err != nil {
				return nil, err
			}
			if body != nil {
				stored, err := read(filepath.Join(base, "body.md"))
				if err != nil || !bytes.Equal(body, stored) {
					return nil, fmt.Errorf("imported resource %d body differs from its metadata", id)
				}
				item.Body = stored
			}
			if body == nil {
				if _, err := os.Lstat(filepath.Join(root, directory, base, "body.md")); !errors.Is(err, os.ErrNotExist) {
					return nil, fmt.Errorf("imported resource %d has an unexpected body", id)
				}
			}
		} else {
			if len(data.Tables["resource_versions"].Rows) != 0 {
				return nil, errors.New("inactive resource has a current version")
			}
			if _, err := os.Lstat(filepath.Join(root, directory, base, "body.md")); !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("inactive resource %d has an unexpected body", id)
			}
		}
		result.Resources = append(result.Resources, item)
	}
	sort.Slice(result.Resources, func(i, j int) bool { return result.Resources[i].SourceID < result.Resources[j].SourceID })
	return result, nil
}

func importedKnowledgeRow(table knowledgeGitTable, key string, id int64) (map[string]knowledgeGitCell, error) {
	if len(table.Columns) == 0 {
		return nil, errors.New("imported metadata is missing a table")
	}
	var found map[string]knowledgeGitCell
	for _, cells := range table.Rows {
		row, err := importedCells(table, cells)
		if err != nil {
			return nil, err
		}
		value, err := importedNullableInt(row, key)
		if err != nil {
			return nil, err
		}
		if value != nil && *value == id {
			if found != nil {
				return nil, errors.New("duplicate imported resource identity")
			}
			found = row
		}
	}
	if found == nil {
		return nil, fmt.Errorf("imported metadata has no %s %d", key, id)
	}
	return found, nil
}

func importedCells(table knowledgeGitTable, cells []knowledgeGitCell) (map[string]knowledgeGitCell, error) {
	if len(cells) != len(table.Columns) {
		return nil, errors.New("imported metadata row has wrong column count")
	}
	row := make(map[string]knowledgeGitCell, len(cells))
	for i, col := range table.Columns {
		if _, ok := row[col]; ok {
			return nil, errors.New("imported metadata has duplicate columns")
		}
		row[col] = cells[i]
	}
	return row, nil
}

func importedText(row map[string]knowledgeGitCell, key string) (string, error) {
	cell, ok := row[key]
	v, valid := cell.Value.(string)
	if !ok || cell.Type != "text" || !valid {
		return "", fmt.Errorf("imported metadata has invalid %s", key)
	}
	return v, nil
}
func importedNullableInt(row map[string]knowledgeGitCell, key string) (*int64, error) {
	cell, ok := row[key]
	if !ok {
		return nil, fmt.Errorf("imported metadata lacks %s", key)
	}
	if cell.Type == "null" && cell.Value == nil {
		return nil, nil
	}
	n, ok := cell.Value.(json.Number)
	if cell.Type != "integer" || !ok {
		return nil, fmt.Errorf("imported metadata has invalid %s", key)
	}
	v, err := strconv.ParseInt(string(n), 10, 64)
	if err != nil {
		return nil, err
	}
	return &v, nil
}
func importedBytes(row map[string]knowledgeGitCell, key string) ([]byte, error) {
	cell, ok := row[key]
	if !ok {
		return nil, fmt.Errorf("imported metadata lacks %s", key)
	}
	switch cell.Type {
	case "null":
		if cell.Value == nil {
			return nil, nil
		}
	case "text":
		if v, ok := cell.Value.(string); ok {
			return []byte(v), nil
		}
	case "blob":
		if v, ok := cell.Value.(string); ok {
			return hex.DecodeString(v)
		}
	}
	return nil, fmt.Errorf("imported metadata has invalid %s", key)
}

// Resolve matches a live imported URI, exact title or source external ID.
func (catalog *ImportedKnowledge) Resolve(query string) (*ImportedKnowledgeResource, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	type candidate struct {
		resource *ImportedKnowledgeResource
		rank     int
	}
	var matches []candidate
	for i := range catalog.Resources {
		item := &catalog.Resources[i]
		rank := 4
		aliasMatch := false
		for _, alias := range item.Aliases {
			if alias == query {
				aliasMatch = true
				break
			}
		}
		if item.URI == query {
			rank = 0
		} else if aliasMatch {
			rank = 1
		} else if item.Title == query {
			rank = 2
		} else if item.ExternalID == query {
			rank = 3
		} else if !sqliteLike(item.Title, "%"+query+"%") && !sqliteLike(item.ExternalID, "%"+query+"%") {
			continue
		}
		matches = append(matches, candidate{item, rank})
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].rank != matches[j].rank {
			return matches[i].rank < matches[j].rank
		}
		return matches[i].resource.URI < matches[j].resource.URI
	})
	if len(matches) == 0 {
		return nil, nil
	}
	if len(matches) == 1 || matches[0].rank == 0 {
		return matches[0].resource, nil
	}
	return nil, fmt.Errorf("%q matches more than one imported knowledge resource", query)
}

// Graph traverses imported current edges through the existing graph walker.
func (catalog *ImportedKnowledge) Graph(ctx context.Context, query string, options GraphOptions) (string, error) {
	if options.Direction == "" {
		options.Direction = "both"
	}
	if options.Direction != "both" && options.Direction != "in" && options.Direction != "out" {
		return "", errors.New("direction must be in, out, or both")
	}
	if options.Depth < 0 || options.Limit < 0 {
		return "", errors.New("graph depth and limit must be non-negative")
	}
	start, err := catalog.Resolve(query)
	if err != nil {
		return "", err
	}
	if start == nil {
		return "", fmt.Errorf("imported knowledge resource not found: %s", query)
	}
	g, err := catalog.graph(ctx)
	if err != nil {
		return "", err
	}
	edges, err := g.traverse(ctx, start.URI, options.Relation, options.Direction, options.Depth, options.Limit)
	if err != nil {
		return "", err
	}
	if len(edges) == 0 {
		return fmt.Sprintf("No matching relationships from %s\n", start.URI), nil
	}
	return renderGraphEdges(edges), nil
}

func (catalog *ImportedKnowledge) graph(ctx context.Context) (*codeGraph, error) {
	g := &codeGraph{resources: map[string]struct{}{}, outgoing: map[string][]int{}, incoming: map[string][]int{}}
	ids := map[int64]string{}
	for _, item := range catalog.Resources {
		ids[item.SourceID] = item.URI
		g.resources[item.URI] = struct{}{}
	}
	for _, item := range catalog.Resources {
		if item.CurrentVersion == nil {
			continue
		}
		table := item.data.Tables["edges"]
		for _, cells := range table.Rows {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			row, err := importedCells(table, cells)
			if err != nil {
				return nil, err
			}
			edgeVersion, err := importedNullableInt(row, "source_version_id")
			if err != nil || edgeVersion == nil || *edgeVersion != *item.CurrentVersion {
				return nil, errors.New("imported edge belongs to a different source version")
			}
			src, err := importedNullableInt(row, "src_resource_id")
			if err != nil || src == nil {
				return nil, errors.New("invalid imported edge source")
			}
			source := ids[*src]
			if source == "" {
				source = item.data.References[strconv.FormatInt(*src, 10)]
			}
			if source == "" {
				return nil, errors.New("imported edge source is unknown")
			}
			dst, err := importedNullableInt(row, "dst_resource_id")
			if err != nil {
				return nil, err
			}
			target, raw := "", ""
			if dst != nil {
				uri := ids[*dst]
				if _, active := g.resources[uri]; active {
					target = uri
				} else {
					raw = uri
				}
				if target == "" && raw == "" {
					raw = item.data.References[strconv.FormatInt(*dst, 10)]
				}
			}
			if target == "" && raw == "" {
				if cell := row["dst_ref"]; cell.Type == "text" {
					raw, _ = cell.Value.(string)
				}
			}
			if target == "" && raw == "" {
				return nil, errors.New("imported edge destination is unknown")
			}
			kind, err := importedText(row, "relation")
			if err != nil {
				return nil, err
			}
			confidence, err := importedText(row, "confidence")
			if err != nil {
				return nil, err
			}
			edge := graphEdge{source: source, target: target, rawTarget: raw, kind: kind, confidence: confidence, ordinal: len(g.edges), resolveReference: dst != nil}
			g.edges = append(g.edges, edge)
			g.outgoing[source] = append(g.outgoing[source], edge.ordinal)
			if target != "" {
				g.incoming[target] = append(g.incoming[target], edge.ordinal)
			}
		}
	}
	return g, nil
}
