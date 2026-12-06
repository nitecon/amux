// Authored bundle loading follows agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nitecon/amux/memory"
)

const knowledgeMaxFiles = 10000

// KnowledgeBundle is a read-only snapshot of one authored checkout bundle.
type KnowledgeBundle struct {
	Version     string
	Documents   []KnowledgeDocument
	Diagnostics []KnowledgeDiagnostic
}

// ValidateKnowledgeBundle returns the pinned bundle summary and diagnostics
// without opening an index or contacting the gateway.
func ValidateKnowledgeBundle(ctx context.Context, directory, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("OKF bundle path is required")
	}
	name, err := checkoutPath(directory, name)
	if err != nil {
		return "", err
	}
	bundle, err := LoadKnowledgeBundle(ctx, name)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "OKF %s: %d concepts, %d diagnostics\n", bundle.Version, len(bundle.Documents), len(bundle.Diagnostics))
	for _, diagnostic := range bundle.Diagnostics {
		fmt.Fprintf(&out, "%s %s %s: %s\n", diagnostic.Level, diagnostic.Code, diagnostic.Path, diagnostic.Message)
	}
	return out.String(), nil
}

// LoadKnowledgeBundle reads only the explicitly selected bundle directory.
// It does not index files, persist state, or synthesize code resources.
func LoadKnowledgeBundle(ctx context.Context, directory string) (*KnowledgeBundle, error) {
	root, err := absoluteCheckoutPath(".", directory)
	if err != nil {
		return nil, err
	}
	root, err = resolveFilesystemPath(root)
	if err != nil {
		return nil, fmt.Errorf("resolve OKF bundle root: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("OKF bundle root is not a directory: %s", root)
	}
	var paths []string
	var collect func(string, map[string]bool) error
	collect = func(dir string, ancestors map[string]bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		canonical, err := resolveFilesystemPath(dir)
		if err != nil {
			return err
		}
		if ancestors[canonical] {
			return fmt.Errorf("OKF bundle contains a directory symlink cycle: %s", dir)
		}
		ancestors[canonical] = true
		defer delete(ancestors, canonical)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := filepath.Join(dir, entry.Name())
			info, err := os.Lstat(name)
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				resolved, err := resolveFilesystemPath(name)
				if err != nil {
					return err
				}
				if !knowledgeContained(root, resolved) {
					return fmt.Errorf("OKF symlink escapes bundle: %s", name)
				}
				info, err = os.Stat(name)
				if err != nil {
					return err
				}
			}
			if info.IsDir() {
				if err := collect(name, ancestors); err != nil {
					return err
				}
			} else if filepath.Ext(name) == ".md" {
				if !info.Mode().IsRegular() {
					return fmt.Errorf("OKF concept is not a regular file: %s", name)
				}
				if len(paths) >= knowledgeMaxFiles {
					return fmt.Errorf("OKF bundle exceeds file limit of %d", knowledgeMaxFiles)
				}
				paths = append(paths, name)
			}
		}
		return nil
	}
	if err := collect(root, map[string]bool{}); err != nil {
		return nil, err
	}
	sort.Strings(paths)
	bundle := &KnowledgeBundle{Version: "0.2", Documents: make([]KnowledgeDocument, 0, len(paths))}
	versionFound := false
	for _, filename := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		canonical, err := resolveFilesystemPath(filename)
		if err != nil {
			return nil, err
		}
		if !knowledgeContained(root, canonical) {
			return nil, fmt.Errorf("OKF concept symlink escapes bundle: %s", filename)
		}
		id, err := filepath.Rel(root, canonical)
		if err != nil {
			return nil, err
		}
		id = strings.ReplaceAll(filepath.ToSlash(id), `\`, "/")
		file, err := openKnowledgeFile(canonical)
		if err != nil {
			return nil, err
		}
		info, err := file.Stat()
		if err != nil {
			file.Close()
			return nil, err
		}
		if !info.Mode().IsRegular() {
			file.Close()
			return nil, fmt.Errorf("OKF concept is not a regular file: %s", filename)
		}
		data, readErr := io.ReadAll(io.LimitReader(file, knowledgeMaxDocumentBytes+1))
		closeErr := file.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		doc, err := ParseKnowledgeDocument(id, string(data))
		if err != nil {
			return nil, err
		}
		if !versionFound {
			if version, ok := knowledgeString(doc.Document.Metadata, "okf_version"); ok {
				bundle.Version = version
				versionFound = true
			}
		}
		bundle.Documents = append(bundle.Documents, doc)
	}
	ResolveKnowledgeLinks(bundle.Documents)
	for _, doc := range bundle.Documents {
		bundle.Diagnostics = append(bundle.Diagnostics, doc.Diagnostics...)
	}
	return bundle, nil
}

func knowledgeContained(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// ResolveAuthoredKnowledge resolves only the supplied authored snapshot.
// Project and origin are opaque identity inputs, never parsed from a URI.
// A nil document means no match; multiple matches return an ambiguity error.
func ResolveAuthoredKnowledge(bundle *KnowledgeBundle, project, origin, query string) (*KnowledgeDocument, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	type match struct {
		doc  *KnowledgeDocument
		uri  string
		rank int
	}
	matches := []match{}
	// Several filesystem paths can normalize to one canonical resource (for
	// example an in-bundle symlink). The reference index upserts that identity
	// in bundle order, so the last document supplies the current version.
	resources := make(map[string]*KnowledgeDocument, len(bundle.Documents))
	for i := range bundle.Documents {
		doc := &bundle.Documents[i]
		uri := "okf://" + project + "/" + origin + "/" + doc.ID
		resources[uri] = doc
	}
	for uri, doc := range resources {
		if uri != query && !sqliteLike(doc.Title, "%"+query+"%") && !sqliteLike(doc.ID, "%"+query+"%") {
			continue
		}
		rank := 3
		if uri == query {
			rank = 0
		} else if doc.Title == query {
			rank = 1
		} else if doc.ID == query {
			rank = 2
		}
		matches = append(matches, match{doc, uri, rank})
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].rank != matches[j].rank {
			return matches[i].rank < matches[j].rank
		}
		return matches[i].uri < matches[j].uri
	})
	if len(matches) > 20 {
		matches = matches[:20]
	}
	if len(matches) == 0 {
		return nil, nil
	}
	if len(matches) == 1 || matches[0].uri == query {
		return matches[0].doc, nil
	}
	var details strings.Builder
	for _, m := range matches {
		fmt.Fprintf(&details, "  %s (%s)\n", m.uri, m.doc.Kind)
	}
	return nil, fmt.Errorf("'%s' matches more than one resource:\n%s", query, strings.TrimSuffix(details.String(), "\n"))
}

// RenderKnowledgeDocument returns the resource-document projection used by
// pinned virtual reads, retaining stored frontmatter and body bytes.
func RenderKnowledgeDocument(doc KnowledgeDocument) string {
	return memory.RenderOKFDocument(doc.Document)
}
