package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// ParserVersion identifies the runtime and grammars behind persisted positions.
const ParserVersion = "tree-sitter-go/0.24.0;cpp/0.23.4;go/0.23.4;rust/0.23.3;python/0.23.6;typescript/0.23.2;c-sharp/0.23.1;relationships/1"

// IndexWriter is the gateway persistence operation used by checkout indexing.
// Keeping transport behind this boundary also lets gateway handlers use tools
// validation without importing their own client implementation.
type IndexWriter interface {
	SaveCodeIndex(context.Context, storage.CodeIndex) error
	Projects(context.Context) ([]storage.ProjectOverview, error)
}

// Index publishes this checkout's current snapshot to its gateway.
// The caller supplies the gateway project binding, independently of directory.
func Index(ctx context.Context, gateway IndexWriter, project, directory string) (*storage.CodeIndex, error) {
	return (CheckoutTools{}).Index(ctx, gateway, project, directory)
}

func (ops CheckoutTools) Index(ctx context.Context, gateway IndexWriter, project, directory string) (*storage.CodeIndex, error) {
	selected, err := selectedIndexProject(ctx, gateway, project)
	if err != nil {
		return nil, err
	}
	var index *storage.CodeIndex
	if selected.Kind == "adhoc" && selected.CanonicalRemote == nil {
		local, resolveErr := projectid.FromParts(directory, "")
		if resolveErr != nil {
			return nil, resolveErr
		}
		index, err = buildIndex(ctx, project, local, "", true)
	} else {
		index, err = ops.BuildIndex(ctx, project, directory)
	}
	if err != nil {
		return nil, err
	}
	if err := gateway.SaveCodeIndex(ctx, *index); err != nil {
		return nil, err
	}
	return index, nil
}

func selectedIndexProject(ctx context.Context, gateway IndexWriter, project string) (*storage.Project, error) {
	projects, err := gateway.Projects(ctx)
	if err != nil {
		return nil, fmt.Errorf("load selected project: %w", err)
	}
	var selected *storage.Project
	for i := range projects {
		if projects[i].Ident == project {
			if selected != nil {
				return nil, fmt.Errorf("selected project %q is ambiguous", project)
			}
			selected = &projects[i].Project
		}
	}
	if selected == nil {
		return nil, fmt.Errorf("selected project %q was not found", project)
	}
	return selected, nil
}

// BuildIndex reads one checkout's current files, including uncommitted changes.
// Hashes and positions come from the same bytes; persistence is separate CRUD.
func BuildIndex(ctx context.Context, project, directory string) (*storage.CodeIndex, error) {
	return (CheckoutTools{}).BuildIndex(ctx, project, directory)
}

func (ops CheckoutTools) BuildIndex(ctx context.Context, project, directory string) (*storage.CodeIndex, error) {
	checkout, err := ops.git().Resolve(ctx, directory)
	if err != nil {
		return nil, err
	}
	if checkout.Upstream == "" {
		return nil, fmt.Errorf("code indexing requires a repository origin")
	}
	revision, err := ops.git().Observe(ctx, checkout.Directory, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	return buildIndex(ctx, project, checkout, strings.TrimSpace(revision), false)
}

func buildIndex(ctx context.Context, project string, checkout projectid.Identity, revision string, local bool) (*storage.CodeIndex, error) {
	index := &storage.CodeIndex{ProjectIdent: project, CheckoutID: checkout.ID, Repository: checkout.Upstream, Revision: revision, ParserVersion: ParserVersion, Files: []storage.CodeIndexFile{}}
	var paths []string
	var traversalError error
	options := checkoutWalkOptions{onError: func(path string, err error) {
		traversalError = errors.Join(traversalError, fmt.Errorf("index %s: %w", path, err))
	}}
	if err := walkCheckoutWithOptions(ctx, checkout.Directory, -1, options, func(path string, entry os.DirEntry) {
		if !entry.Type().IsRegular() {
			return
		}
		paths = append(paths, path)
	}); err != nil {
		return nil, err
	}
	if traversalError != nil {
		return nil, traversalError
	}
	sort.Strings(paths)
	for _, path := range paths {
		path = filepath.ToSlash(path)
		info, err := os.Stat(filepath.Join(checkout.Directory, path))
		if err != nil {
			return nil, err
		}
		var symbols []SymbolRecord
		var relationships []relationship
		var languageName, contentHash string
		if language, err := symbolLanguages(path); err == nil {
			parsed, err := parseSyntax(ctx, checkout.Directory, path, true)
			if err != nil {
				return nil, fmt.Errorf("index %s: %w", path, err)
			}
			sum := sha256.Sum256([]byte(parsed.source))
			contentHash, languageName, symbols, relationships = hex.EncodeToString(sum[:]), language.name, parsed.symbols, parsed.relationships
		} else {
			contentHash, err = hashIndexFile(ctx, filepath.Join(checkout.Directory, path))
			if err != nil {
				return nil, err
			}
		}
		data, err := json.Marshal(symbols)
		if err != nil {
			return nil, err
		}
		edges, err := json.Marshal(relationships)
		if err != nil {
			return nil, err
		}
		index.Files = append(index.Files, storage.CodeIndexFile{Path: path, ContentHash: contentHash, Language: languageName, ModifiedAt: info.ModTime().Unix(), Symbols: data, Relationships: edges})
	}
	index.ContentFingerprint = codeIndexFingerprint(index.Files)
	if local {
		index.Revision = index.ContentFingerprint
	}
	return index, nil
}

// ValidateCodeIndex checks data supplied by a client before gateway persistence.
// The adapter supplies the authenticated route's project and canonical remote.
func ValidateCodeIndex(index storage.CodeIndex, project, repository string) error {
	if index.ProjectIdent != project || index.Repository != repository {
		return fmt.Errorf("code index does not match its gateway project repository")
	}
	if id, err := uuid.Parse(index.CheckoutID); err != nil || id.String() != index.CheckoutID {
		return fmt.Errorf("invalid code index checkout identity")
	}
	if index.ParserVersion != ParserVersion || !validIndexHash(index.ContentFingerprint, 64) || !validIndexHash(index.Revision, 40) && !validIndexHash(index.Revision, 64) {
		return fmt.Errorf("invalid code index version or fingerprint")
	}
	if repository == "" && index.Revision != index.ContentFingerprint {
		return fmt.Errorf("local code index revision does not match its fingerprint")
	}
	paths := make(map[string]bool, len(index.Files))
	for _, file := range index.Files {
		if !filepath.IsLocal(file.Path) || filepath.ToSlash(filepath.Clean(file.Path)) != file.Path || strings.Contains(file.Path, "\\") || paths[file.Path] || !validIndexHash(file.ContentHash, 64) {
			return fmt.Errorf("invalid or duplicate code index path %q", file.Path)
		}
		paths[file.Path] = true
		var symbols []SymbolRecord
		if err := json.Unmarshal(file.Symbols, &symbols); err != nil {
			return fmt.Errorf("invalid code index symbols for %q", file.Path)
		}
		var relationships []relationship
		if err := json.Unmarshal(file.Relationships, &relationships); err != nil {
			return fmt.Errorf("invalid code index relationships for %q", file.Path)
		}
		if language, err := symbolLanguages(file.Path); err != nil {
			if file.Language != "" || len(symbols) != 0 || len(relationships) != 0 {
				return fmt.Errorf("unexpected symbols in non-code file %q", file.Path)
			}
		} else if language.name != file.Language {
			return fmt.Errorf("invalid code index language for %q", file.Path)
		}
		for _, symbol := range symbols {
			if symbol.File != file.Path || symbol.Language != file.Language || symbol.StartLine < 1 || symbol.EndLine < symbol.StartLine || symbol.StartByte < 0 || symbol.EndByte < symbol.StartByte {
				return fmt.Errorf("invalid code index source positions for %q", file.Path)
			}
		}
		sources := make(map[string]string, len(symbols))
		for i, key := range stableSymbolKeys(symbols) {
			sources[key] = symbols[i].Name
		}
		for _, edge := range relationships {
			switch edge.Kind {
			case "calls", "imports", "inherits", "implements":
			default:
				return fmt.Errorf("invalid code index relationship kind for %q", file.Path)
			}
			if edge.Confidence != "extracted" && edge.Confidence != "ambiguous" || strings.TrimSpace(edge.Target) == "" || edge.StartLine < 1 || edge.EndLine < edge.StartLine || edge.StartByte < 0 || edge.EndByte < edge.StartByte {
				return fmt.Errorf("invalid code index relationship for %q", file.Path)
			}
			if edge.SourceStableKey != "" {
				if name, found := sources[edge.SourceStableKey]; !found || name != edge.SourceSymbol {
					return fmt.Errorf("invalid code index relationship source for %q", file.Path)
				}
			}
		}
	}
	if index.ContentFingerprint != codeIndexFingerprint(index.Files) {
		return fmt.Errorf("code index fingerprint does not match its files")
	}
	return nil
}

func codeIndexFingerprint(files []storage.CodeIndexFile) string {
	ordered := append([]storage.CodeIndexFile(nil), files...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })
	fingerprint := sha256.New()
	fmt.Fprintln(fingerprint, ParserVersion)
	for _, file := range ordered {
		fmt.Fprintf(fingerprint, "%s\x00%s\x00%d\n", file.Path, file.ContentHash, file.ModifiedAt)
	}
	return hex.EncodeToString(fingerprint.Sum(nil))
}

func hashIndexFile(ctx context.Context, path string) (string, error) {
	file, err := openRegularKnowledgeFile(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := file.Read(buffer)
		hash.Write(buffer[:n])
		if err == io.EOF {
			return hex.EncodeToString(hash.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}

func validIndexHash(value string, size int) bool {
	if len(value) != size {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
