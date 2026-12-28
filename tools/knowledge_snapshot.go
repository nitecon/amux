package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nitecon/amux/desktop/hidewindow"
	"github.com/nitecon/amux/storage"
)

// KnowledgeResource is a current checkout resource. Imported metadata retains
// its original typed source rows and canonical URI.
type KnowledgeResource struct {
	URI, ExternalID, Namespace, Kind, Title, Status, Authority, OriginKind, OriginID string
	Body                                                                             string
	Aliases                                                                          []string
	Metadata                                                                         json.RawMessage
	Document                                                                         *KnowledgeDocument
	HasDocument                                                                      bool
	currentActor                                                                     bool
	currentExternal                                                                  bool
}

// KnowledgeSnapshot is a read-only view of one selected checkout.
type KnowledgeSnapshot struct {
	Resources []KnowledgeResource
	graph     *codeGraph
	index     *storage.CodeIndex
	access    KnowledgeAccessGateway
}

// LoadKnowledgeSnapshot composes the current selected checkout. A nil roots
// slice discovers tracked imports; a non-nil slice selects explicit roots.
func LoadKnowledgeSnapshot(ctx context.Context, gateway IndexGateway, project, directory string, roots []string) (*KnowledgeSnapshot, error) {
	return (CheckoutTools{}).LoadKnowledgeSnapshot(ctx, gateway, project, directory, roots)
}

func (ops CheckoutTools) LoadKnowledgeSnapshot(ctx context.Context, gateway IndexGateway, project, directory string, roots []string) (*KnowledgeSnapshot, error) {
	index, err := ops.currentIndex(ctx, gateway, project, directory)
	if err != nil {
		return nil, err
	}
	var access KnowledgeAccessGateway
	if candidate, ok := gateway.(KnowledgeAccessGateway); ok {
		access = candidate
	}
	return ops.snapshotFromIndex(ctx, index, project, directory, roots, access, gateway == nil)
}

func (ops CheckoutTools) snapshotFromIndex(ctx context.Context, index *storage.CodeIndex, project, directory string, roots []string, access KnowledgeAccessGateway, local bool) (*KnowledgeSnapshot, error) {
	checkout, err := ops.indexedCheckout(ctx, index, directory)
	if err != nil {
		return nil, err
	}
	public, err := ops.graphPublicNamespace(ctx, checkout.Directory, index.Repository == "")
	if err != nil {
		return nil, err
	}
	authored, err := ops.loadCheckoutAuthoredKnowledge(ctx, index, directory)
	if err != nil {
		return nil, err
	}
	if roots == nil {
		roots, err = ops.trackedKnowledgeImports(ctx, checkout.Directory, index.Repository == "")
		if err != nil {
			return nil, err
		}
	}
	snapshot := &KnowledgeSnapshot{index: index, graph: &codeGraph{resources: map[string]struct{}{}, outgoing: map[string][]int{}, incoming: map[string][]int{}}}
	snapshot.access = access
	positions := map[string]int{}
	add := func(resource KnowledgeResource) error {
		if _, exists := positions[resource.URI]; resource.URI == "" || exists {
			return fmt.Errorf("duplicate or empty knowledge resource URI %q", resource.URI)
		}
		positions[resource.URI] = len(snapshot.Resources)
		snapshot.Resources = append(snapshot.Resources, resource)
		snapshot.graph.resources[resource.URI] = struct{}{}
		return nil
	}
	addExternal := func(uri string) error {
		if index, exists := positions[uri]; exists {
			current := &snapshot.Resources[index]
			current.ExternalID, current.Namespace, current.Kind, current.Title = uri, "external", "external", uri
			current.Status, current.Authority, current.OriginKind, current.OriginID = "stable", "derived", "external", uri
			current.currentActor, current.currentExternal = false, true
			return nil
		}
		return add(KnowledgeResource{URI: uri, ExternalID: uri, Namespace: "external", Kind: "external", Title: uri, Status: "stable", Authority: "derived", OriginKind: "external", OriginID: uri, currentExternal: true})
	}
	var parts []*codeGraph
	type documentProducer struct {
		document KnowledgeDocument
		origin   string
	}
	var documentProducers []documentProducer
	authGraph, err := authored.graph(ctx)
	if err != nil {
		return nil, err
	}
	parts = append(parts, authGraph)
	for _, doc := range authored.bundle.Documents {
		if strings.TrimSpace(doc.Kind) == "" || strings.TrimSpace(doc.Title) == "" {
			return nil, fmt.Errorf("authored knowledge %q requires nonempty kind and title", doc.ID)
		}
		if doc.Status != "draft" && doc.Status != "stable" && doc.Status != "deprecated" {
			return nil, fmt.Errorf("authored knowledge %q has invalid status %q", doc.ID, doc.Status)
		}
		item := doc
		if err := add(KnowledgeResource{URI: authored.uri(doc.ID), ExternalID: doc.ID, Namespace: "okf", Kind: doc.Kind, Title: doc.Title, Status: doc.Status, Authority: "repository", OriginKind: "repository", OriginID: authored.origin, Body: doc.Document.Body, Document: &item, HasDocument: true}); err != nil {
			return nil, err
		}
		documentProducers = append(documentProducers, documentProducer{doc, authored.origin})
	}
	exclude := []string{".agents/knowledge"}
	rootsSeen := map[string]bool{}
	localScope := ""
	for _, root := range roots {
		root = filepath.ToSlash(root)
		if rootsSeen[root] {
			return nil, fmt.Errorf("duplicate knowledge import root %q", root)
		}
		rootsSeen[root] = true
		imported, err := loadImportedKnowledge(ctx, checkout.Directory, root, project, local)
		if err != nil {
			return nil, fmt.Errorf("knowledge import %q: %w", root, err)
		}
		if local {
			if localScope != "" && localScope != imported.DestinationProject {
				return nil, fmt.Errorf("checkout knowledge imports have inconsistent destination projects")
			}
			localScope = imported.DestinationProject
		}
		exclude = append(exclude, root)
		graph, err := imported.graph(ctx)
		if err != nil {
			return nil, err
		}
		parts = append(parts, graph)
		for _, item := range imported.Resources {
			resource, err := importedSnapshotResource(item)
			if err != nil {
				return nil, err
			}
			if err = add(resource); err != nil {
				return nil, err
			}
		}
	}
	code, err := buildCodeGraph(ctx, index, public)
	if err != nil {
		return nil, err
	}
	parts = append(parts, code)
	sourceBodies := make(map[string]string)
	var markdownExternal []string
	for _, file := range index.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		skip := false
		for _, root := range exclude {
			if file.Path == root || strings.HasPrefix(file.Path, root+"/") {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		markdown := strings.EqualFold(filepath.Ext(file.Path), ".md") || strings.EqualFold(filepath.Ext(file.Path), ".markdown")
		synth := file.Language != "" && isProjectKnowledge(file.Path)
		if !markdown && file.Language == "" {
			continue
		}
		name := filepath.Join(checkout.Directory, filepath.FromSlash(file.Path))
		resolved, err := resolveFilesystemPath(name)
		if err != nil {
			return nil, err
		}
		if !knowledgeContained(checkout.Directory, resolved) {
			return nil, fmt.Errorf("knowledge source escapes checkout: %s", file.Path)
		}
		data, err := readKnowledgeSource(resolved)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != file.ContentHash {
			return nil, fmt.Errorf("knowledge source changed after indexing: %s", file.Path)
		}
		if !utf8.Valid(data) {
			return nil, fmt.Errorf("knowledge source is not UTF-8: %s", file.Path)
		}
		if file.Language != "" {
			sourceBodies[file.Path] = string(data)
		}
		if markdown {
			title := knowledgeFirstHeading(string(data))
			if title == "" {
				title = file.Path
			}
			uri := "doc://" + public + "/" + file.Path
			if err = add(KnowledgeResource{URI: uri, ExternalID: file.Path, Namespace: "docs", Kind: "markdown", Title: title, Status: "stable", Authority: "repository", OriginKind: "repository", OriginID: public, Body: string(data), HasDocument: true}); err != nil {
				return nil, err
			}
			links := markdownKnowledgeLinks(string(data))
			graph := &codeGraph{resources: map[string]struct{}{uri: {}}, outgoing: map[string][]int{}, incoming: map[string][]int{}}
			for _, link := range links {
				edge := graphEdge{source: uri, rawTarget: link.Target, kind: "links_to", confidence: "extracted", line: link.Line}
				if strings.HasPrefix(link.Target, "http") {
					edge.kind = "cites"
				}
				if link.External {
					markdownExternal = append(markdownExternal, link.Target)
					edge.target = link.Target
					edge.rawTarget = ""
					edge.kind = "cites"
					edge.confidence = "resolved"
				}
				edge.ordinal = len(graph.edges)
				graph.edges = append(graph.edges, edge)
			}
			parts = append(parts, graph)
		}
		if synth {
			docs, err := SynthesizeCodeKnowledge(ctx, file, string(data))
			if err != nil {
				return nil, err
			}
			graph := &codeGraph{resources: map[string]struct{}{}, outgoing: map[string][]int{}, incoming: map[string][]int{}}
			for _, doc := range docs {
				uri := "okf://" + public + "/okf-synth/" + doc.ID
				item := doc
				if err = add(KnowledgeResource{URI: uri, ExternalID: doc.ID, Namespace: "okf", Kind: doc.Kind, Title: doc.Title, Status: doc.Status, Authority: "derived", OriginKind: "local-derived", OriginID: "okf-synth", Body: doc.Document.Body, Document: &item, HasDocument: true}); err != nil {
					return nil, err
				}
				documentProducers = append(documentProducers, documentProducer{doc, "okf-synth"})
				graph.resources[uri] = struct{}{}
				for _, link := range doc.Links {
					edge := graphEdge{source: uri, rawTarget: link.Target, kind: "links_to", confidence: "extracted", line: link.Line}
					if link.External {
						edge.target, edge.rawTarget, edge.kind, edge.confidence = link.Target, "", "cites", "resolved"
					} else if link.ResolvedID != "" {
						edge.target, edge.rawTarget, edge.confidence = "okf://"+public+"/okf-synth/"+link.ResolvedID, "", "resolved"
					}
					edge.ordinal = len(graph.edges)
					graph.edges = append(graph.edges, edge)
				}
			}
			parts = append(parts, graph)
		}
	}
	// Preserve the source index's file and symbol names and stable identifiers.
	for _, file := range index.Files {
		fileURI := "repo://" + public + "/" + file.Path
		if err := add(KnowledgeResource{URI: fileURI, ExternalID: file.Path, Namespace: "file", Kind: "file", Title: file.Path, Status: "stable", Authority: "repository", OriginKind: "repository", OriginID: public, Body: sourceBodies[file.Path], HasDocument: true}); err != nil {
			return nil, err
		}
		var symbols []SymbolRecord
		if err := json.Unmarshal(file.Symbols, &symbols); err != nil {
			return nil, fmt.Errorf("decode symbols for %s: %w", file.Path, err)
		}
		keys := stableSymbolKeys(symbols)
		for i, symbol := range symbols {
			if err := add(KnowledgeResource{URI: "symbol://" + public + "/" + file.Path + "#" + keys[i], ExternalID: keys[i], Namespace: "symbol", Kind: "symbol/" + symbol.Kind, Title: symbol.Name, Status: "stable", Authority: "derived", OriginKind: "local-derived", OriginID: fileURI, HasDocument: true}); err != nil {
				return nil, err
			}
		}
	}
	for _, uri := range markdownExternal {
		if err := addExternal(uri); err != nil {
			return nil, err
		}
	}
	// The pinned index processes synthesized concepts before the conventional
	// authored bundle; each concept ensures verifiers before external links.
	for stage := 0; stage < 2; stage++ {
		if stage == 1 {
			// The authored bundle ensures all of its concept rows before links.
			for _, producer := range documentProducers {
				if producer.origin == "okf-synth" {
					continue
				}
				uri := authored.uri(producer.document.ID)
				current := &snapshot.Resources[positions[uri]]
				if current.currentExternal {
					current.ExternalID, current.Namespace, current.Kind, current.Title = producer.document.ID, "okf", producer.document.Kind, producer.document.Title
					current.Status, current.Authority, current.OriginKind, current.OriginID = producer.document.Status, "repository", "repository", producer.origin
					current.currentActor, current.currentExternal = false, false
				}
			}
		}
		for _, producer := range documentProducers {
			if (producer.origin == "okf-synth") != (stage == 0) {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			verifiers, err := knowledgeVerifiers(producer.document)
			if err != nil {
				return nil, err
			}
			for _, verifier := range verifiers {
				uri := "actor:" + verifier.actor
				resource := KnowledgeResource{URI: uri, ExternalID: verifier.actor, Namespace: "actor", Kind: verifier.kind, Title: verifier.actor, Status: "stable", Authority: "repository", OriginKind: "repository", OriginID: producer.origin, currentActor: true}
				if index, ok := positions[uri]; ok {
					current := &snapshot.Resources[index]
					current.Kind, current.Title, current.ExternalID, current.OriginID, current.Status = resource.Kind, resource.Title, resource.ExternalID, resource.OriginID, resource.Status
					current.Namespace, current.Authority, current.OriginKind = "actor", "repository", "repository"
					current.currentActor, current.currentExternal = true, false
					continue
				}
				if err := add(resource); err != nil {
					return nil, err
				}
			}
			for _, link := range producer.document.Links {
				if link.External {
					if err := addExternal(link.Target); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	for _, part := range parts {
		for _, edge := range part.edges {
			if edge.target == "" && edge.resolveReference {
				if _, ok := snapshot.graph.resources[edge.rawTarget]; ok {
					edge.target = edge.rawTarget
					edge.rawTarget = ""
				}
			}
			edge.ordinal = len(snapshot.graph.edges)
			snapshot.graph.edges = append(snapshot.graph.edges, edge)
			snapshot.graph.outgoing[edge.source] = append(snapshot.graph.outgoing[edge.source], edge.ordinal)
			if edge.target != "" {
				snapshot.graph.incoming[edge.target] = append(snapshot.graph.incoming[edge.target], edge.ordinal)
			}
		}
	}
	for _, edge := range snapshot.graph.edges {
		if _, exists := positions[edge.target]; edge.kind == "cites" && edge.target != "" && !exists {
			if err := addExternal(edge.target); err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(snapshot.Resources, func(i, j int) bool { return snapshot.Resources[i].URI < snapshot.Resources[j].URI })
	return snapshot, nil
}

// markdownKnowledgeLinks follows the pinned Markdown producer, whose external
// handling differs from the OKF producer's broader URI recognition.
func markdownKnowledgeLinks(body string) []KnowledgeLink {
	var links []KnowledgeLink
	fenced := false
	for i, line := range markdownLines(body) {
		trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		for remaining := line; ; {
			start := strings.IndexByte(remaining, '[')
			if start < 0 {
				break
			}
			after := remaining[start+1:]
			end := strings.Index(after, "](")
			if end < 0 {
				break
			}
			target := after[end+2:]
			close := strings.IndexByte(target, ')')
			if close < 0 {
				break
			}
			value := strings.TrimSpace(target[:close])
			links = append(links, KnowledgeLink{Label: after[:end], Target: value, External: strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://"), Line: i + 1})
			remaining = target[close+1:]
		}
	}
	return links
}

func isKnowledgeImportMarker(data []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return false
	}
	for _, key := range []string{"source_namespace", "source_project", "destination_project", "source_sha256"} {
		var value string
		if raw, ok := fields[key]; !ok || len(raw) == 0 || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &value) != nil {
			return false
		}
	}
	for _, key := range []string{"step", "total"} {
		var value int
		if raw, ok := fields[key]; !ok || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &value) != nil {
			return false
		}
	}
	var complete bool
	if raw, ok := fields["complete"]; !ok || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &complete) != nil {
		return false
	}
	var excluded map[string]int
	if raw, ok := fields["excluded"]; !ok || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &excluded) != nil || excluded == nil {
		return false
	}
	return true
}

func isTrackedKnowledgeResource(data []byte, id int64) bool {
	var item knowledgeGitResource
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&item) != nil || item.References == nil || len(item.Tables["resources"].Rows) != 1 {
		return false
	}
	if _, ok := item.Tables["resource_versions"]; !ok {
		return false
	}
	if _, ok := item.Tables["edges"]; !ok {
		return false
	}
	row, err := importedKnowledgeRow(item.Tables["resources"], "id", id)
	if err != nil {
		return false
	}
	if _, err = importedText(row, "canonical_uri"); err != nil {
		return false
	}
	if _, err = importedText(row, "project_id"); err != nil {
		return false
	}
	current, err := importedNullableInt(row, "current_version_id")
	return err == nil && (current == nil) == (item.ActiveVersion == nil) && (current == nil || *current == *item.ActiveVersion)
}

func (ops CheckoutTools) trackedKnowledgeImports(ctx context.Context, root string, local bool) ([]string, error) {
	raw, err := ops.git().ReadIndex(ctx, root, "ls-files", "-z", "--cached", "--", ".")

	if err != nil {
		var exit *exec.ExitError
		if local && ctx.Err() == nil && errors.As(err, &exit) && bytes.Contains(exit.Stderr, []byte("not a git repository")) {
			return nil, nil
		}
		return nil, fmt.Errorf("list tracked knowledge manifests: %w", err)
	}
	stagedManifests := map[string][]byte{}
	typedRoots := map[string]bool{}
	for _, name := range bytes.Split(raw, []byte{0}) {
		relative := filepath.ToSlash(string(name))
		base := filepath.Base(relative)
		if base != "manifest.json" && base != "current.json" {
			continue
		}
		if base == "current.json" {
			parent := filepath.ToSlash(filepath.Dir(relative))
			id, err := strconv.ParseInt(filepath.Base(parent), 10, 64)
			if err != nil || strconv.FormatInt(id, 10) != filepath.Base(parent) || filepath.Base(filepath.Dir(parent)) != "resources" {
				continue
			}
			data, err := ops.git().ReadIndex(ctx, root, "show", ":./"+relative)

			if err != nil {
				return nil, fmt.Errorf("read tracked knowledge resource %s: %w", relative, err)
			}
			if isTrackedKnowledgeResource(data, id) {
				typedRoots[filepath.ToSlash(filepath.Dir(filepath.Dir(parent)))] = true
			}
			continue
		}
		data, err := ops.git().ReadIndex(ctx, root, "show", ":./"+relative)
		staged := data
		if err != nil {
			return nil, fmt.Errorf("read tracked manifest %s: %w", relative, err)
		}
		stagedManifests[filepath.ToSlash(filepath.Dir(relative))] = staged
	}
	candidates := map[string]bool{}
	for directory := range typedRoots {
		candidates[directory] = true
	}
	for directory, staged := range stagedManifests {
		if isKnowledgeImportMarker(staged) {
			candidates[directory] = true
			continue
		}
		name := filepath.ToSlash(filepath.Join(directory, "manifest.json"))
		previous, err := ops.git().ReadIndex(ctx, root, "show", "HEAD:./"+name)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil && isKnowledgeImportMarker(previous) {
			candidates[directory] = true
		}
	}
	var roots []string
	for directory := range candidates {
		staged, ok := stagedManifests[directory]
		if !ok || !isKnowledgeImportMarker(staged) {
			return nil, fmt.Errorf("tracked knowledge import %q has a missing or invalid staged manifest", directory)
		}
		relative := filepath.Join(directory, "manifest.json")
		resolved, err := resolveFilesystemPath(filepath.Join(root, relative))
		if err != nil {
			return nil, err
		}
		if !knowledgeContained(root, resolved) {
			return nil, fmt.Errorf("manifest escapes checkout: %s", relative)
		}
		roots = append(roots, directory)
	}
	sort.Strings(roots)
	return roots, nil
}

func knowledgeGitRead(ctx context.Context, root string, args ...string) *exec.Cmd {
	command := append([]string{"-c", "core.hooksPath=" + os.DevNull, "-C", root}, args...)
	cmd := exec.CommandContext(ctx, "git", command...)
	hidewindow.Apply(cmd)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(strings.ToUpper(name), "GIT_") && !strings.EqualFold(name, "LC_ALL") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	return cmd
}

// knowledgeMatches follows the pinned find_resources ordering and limit.
func (snapshot *KnowledgeSnapshot) knowledgeMatches(query string) []*KnowledgeResource {
	if strings.TrimSpace(query) == "" {
		return nil
	}
	var matches []*KnowledgeResource
	for i := range snapshot.Resources {
		item := &snapshot.Resources[i]
		match := item.URI == query || sqliteLike(item.Title, "%"+query+"%") || sqliteLike(item.ExternalID, "%"+query+"%")
		if match {
			matches = append(matches, item)
		}
	}
	priority := func(item *KnowledgeResource) int {
		if item.URI == query {
			return 0
		}
		if item.Title == query {
			return 1
		}
		if item.ExternalID == query {
			return 2
		}
		return 3
	}
	sort.Slice(matches, func(i, j int) bool {
		a, b := priority(matches[i]), priority(matches[j])
		if a != b {
			return a < b
		}
		return matches[i].URI < matches[j].URI
	})
	if len(matches) > 20 {
		matches = matches[:20]
	}
	return matches
}

// Resolve prefers the highest source authority, rejecting same-tier ambiguity.
func (snapshot *KnowledgeSnapshot) Resolve(query string) (*KnowledgeResource, error) {
	matches := snapshot.knowledgeMatches(query)
	if len(matches) == 0 {
		return nil, nil
	}
	rank := func(authority string) int {
		if authority == "repository" {
			return 0
		}
		if authority == "gateway" {
			return 1
		}
		return 2
	}
	best := 2
	for _, item := range matches {
		if value := rank(item.Authority); value < best {
			best = value
		}
	}
	filtered := matches[:0]
	for _, item := range matches {
		if rank(item.Authority) == best {
			filtered = append(filtered, item)
		}
	}
	matches = filtered
	if len(matches) > 1 {
		candidates := make([]string, len(matches))
		for i, item := range matches {
			candidates[i] = fmt.Sprintf("%s (%s)", item.URI, item.Kind)
		}
		return nil, fmt.Errorf("knowledge resource %q is ambiguous; candidates: %s", query, strings.Join(candidates, ", "))
	}
	return matches[0], nil
}

// Graph traverses all composed resource sources using the shared graph walker.
func (snapshot *KnowledgeSnapshot) Graph(ctx context.Context, query string, options GraphOptions) (string, error) {
	if options.Direction == "" {
		options.Direction = "both"
	}
	if options.Direction != "both" && options.Direction != "in" && options.Direction != "out" {
		return "", fmt.Errorf("direction must be in, out, or both")
	}
	if options.Depth < 0 || options.Limit < 0 {
		return "", fmt.Errorf("graph depth and limit must be non-negative")
	}
	item, err := snapshot.Resolve(query)
	if err != nil {
		return "", err
	}
	if item == nil {
		return "", fmt.Errorf("knowledge resource %q was not found", query)
	}
	edges, err := snapshot.graph.traverse(ctx, item.URI, options.Relation, options.Direction, options.Depth, options.Limit)
	if err != nil {
		return "", err
	}
	snapshot.recordKnowledgeAccess(ctx, []string{item.URI})
	if len(edges) == 0 {
		return fmt.Sprintf("No matching relationships from %s\n", item.URI), nil
	}
	return renderGraphEdges(edges), nil
}
