// Current OKF bundle rendering follows agent-memory v1.13.11 (Apache-2.0).
package memory

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nitecon/amux/storage"
)

// OKFCurrentBundle is a non-counting current view of one explicit gateway scope.
type OKFCurrentBundle struct {
	project string
	records []storage.GatewayMemory
}

// LoadOKFCurrentBundle retrieves current rows, without reading revision history.
func LoadOKFCurrentBundle(ctx context.Context, gateway RecordTransport, project string) (*OKFCurrentBundle, error) {
	records, err := CurrentRecords(ctx, gateway, project)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		if record.ProjectIdent != project {
			return nil, fmt.Errorf("gateway returned a memory for a different project")
		}
	}
	return &OKFCurrentBundle{project: project, records: records}, nil
}

// ParseOKFBundle identifies an explicit native gateway scope from a bundle URI.
func ParseOKFBundle(uri string) (string, error) {
	if uri == "okf+memory://global" || uri == "okf+memory://global/" {
		return GlobalScopeIdent, nil
	}
	raw, ok := strings.CutPrefix(uri, "okf+memory://project/")
	raw = strings.TrimRight(raw, "/")
	if !ok || raw == "" || strings.Contains(raw, "/") {
		return "", fmt.Errorf("invalid or unsupported memory bundle %q", uri)
	}
	project, err := url.PathUnescape(raw)
	if err != nil || !utf8.ValidString(project) {
		return "", fmt.Errorf("invalid memory bundle %q", uri)
	}
	if strings.TrimSpace(project) == "" {
		return "", fmt.Errorf("invalid memory bundle %q", uri)
	}
	return RecordProject(context.Background(), project, ProjectScope)
}
func (b *OKFCurrentBundle) uri() string {
	if b.project == GlobalScopeIdent {
		return "okf+memory://global/"
	}
	return "okf+memory://project/" + okfEncode(b.project) + "/"
}
func okfEncode(value string) string {
	const digits = "0123456789ABCDEF"
	var out strings.Builder
	for _, c := range []byte(value) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~", rune(c)) {
			out.WriteByte(c)
		} else {
			out.WriteByte('%')
			out.WriteByte(digits[c>>4])
			out.WriteByte(digits[c&15])
		}
	}
	return out.String()
}
func okfPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return "/"
	}
	if !strings.HasPrefix(path, "/") {
		return "/" + path
	}
	return path
}
func (b *OKFCurrentBundle) resolve(target string) (*storage.GatewayMemory, error) {
	raw := target
	if strings.HasPrefix(raw, "/memories/") {
		raw = strings.TrimPrefix(raw, "/memories/")
		raw = strings.TrimSuffix(raw, ".md")
	} else if strings.HasPrefix(raw, "memory://") {
		address := strings.TrimPrefix(raw, "memory://")
		if projectPath, ok := strings.CutPrefix(address, "project/"); ok {
			separator := strings.LastIndexByte(projectPath, '/')
			if separator <= 0 || separator == len(projectPath)-1 {
				return nil, fmt.Errorf("invalid memory URI")
			}
			project, err := url.PathUnescape(projectPath[:separator])
			if err != nil || !utf8.ValidString(project) || b.project == GlobalScopeIdent || project != b.project {
				return nil, fmt.Errorf("memory URI does not match selected scope")
			}
			raw = projectPath[separator+1:]
		} else if id, ok := strings.CutPrefix(address, "global/"); ok && b.project == GlobalScopeIdent && id != "" && !strings.Contains(id, "/") {
			raw = id
		} else {
			return nil, fmt.Errorf("invalid or mismatched memory URI")
		}
	}
	if err := ValidateScopedLookupIDs([]string{raw}); err != nil {
		return nil, err
	}
	matches := matchCurrentIDs(b.records, []string{raw})
	if matches[0].Error != "" {
		if matches[0].Error == lookupMissing {
			return nil, fmt.Errorf("%s: %w", raw, ErrRecordNotFound)
		}
		return nil, fmt.Errorf("%s: %s", raw, matches[0].Error)
	}
	return matches[0].Memory, nil
}

// Document returns the current stored OKF bytes for a scoped ID or prefix.
func (b *OKFCurrentBundle) Document(target string) (string, error) {
	record, err := b.resolve(target)
	if err != nil {
		return "", err
	}
	return currentRecordOKFDocument(*record)
}

// ResolveID resolves an exact ID, prefix, scoped URI or memory document path
// against this bundle without counting it as an access.
func (b *OKFCurrentBundle) ResolveID(target string) (string, error) {
	record, err := b.resolve(target)
	if err != nil {
		return "", err
	}
	return record.ID, nil
}

type OKFBundleEntry struct {
	Path, Kind string
	ReadOnly   bool
}

// List returns the current bundle view. History is intentionally unavailable.
func (b *OKFCurrentBundle) List(ctx context.Context, path string) ([]OKFBundleEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries := []OKFBundleEntry{}
	switch okfPath(path) {
	case "/":
		return []OKFBundleEntry{{"/index.md", "index", true}, {"/memories/", "directory", true}, {"/types/", "directory", true}, {"/tags/", "directory", true}}, nil
	case "/memories", "/memories/":
		for _, r := range b.records {
			entries = append(entries, OKFBundleEntry{"/memories/" + r.ID + ".md", "document", false})
		}
	case "/types", "/types/":
		values := map[string]bool{}
		for _, r := range b.records {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			document, err := currentRecordOKFDocument(r)
			if errors.Is(err, ErrRecordNoOKF) {
				continue
			}
			if err != nil {
				return nil, err
			}
			concept, err := semanticParseConcept(document)
			if err != nil {
				return nil, err
			}
			if value, ok := concept.fields["type"].(string); ok {
				values[value] = true
			}
		}
		for v := range values {
			entries = append(entries, OKFBundleEntry{"/types/" + okfEncode(v) + "/index.md", "index", true})
		}
	case "/tags", "/tags/":
		values := map[string]bool{}
		for _, r := range b.records {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			for _, tag := range r.Tags {
				values[tag] = true
			}
		}
		for v := range values {
			entries = append(entries, OKFBundleEntry{"/tags/" + okfEncode(v) + "/index.md", "index", true})
		}
	default:
		return nil, fmt.Errorf("invalid current memory bundle path %q", path)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

// Read returns current documents and indexes; historical logs are not exposed.
func (b *OKFCurrentBundle) Read(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path = okfPath(path)
	if path == "/index.md" {
		return b.Index(ctx, nil, nil)
	}
	if item, ok := strings.CutPrefix(path, "/memories/"); ok && strings.HasSuffix(item, ".md") && !strings.Contains(item, "/") {
		return b.Document(strings.TrimSuffix(item, ".md"))
	}
	for _, kind := range []string{"types", "tags"} {
		if value, ok := strings.CutPrefix(path, "/"+kind+"/"); ok && strings.HasSuffix(value, "/index.md") {
			decoded, err := url.PathUnescape(strings.TrimSuffix(value, "/index.md"))
			if err != nil || !utf8.ValidString(decoded) {
				return "", fmt.Errorf("invalid bundle path %q", path)
			}
			if kind == "types" {
				return b.Index(ctx, &decoded, nil)
			}
			return b.Index(ctx, nil, &decoded)
		}
	}
	return "", fmt.Errorf("invalid current memory bundle path %q", path)
}

// Index renders current structured concepts, preserving stored metadata.
func (b *OKFCurrentBundle) Index(ctx context.Context, conceptType, tag *string) (string, error) {
	if conceptType != nil && tag != nil {
		return "", fmt.Errorf("type and tag cannot be combined")
	}
	type row struct {
		id, kind, body, status, stale string
		title, description            *string
	}
	var rows []row
	for _, record := range b.records {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		document, err := currentRecordOKFDocument(record)
		if errors.Is(err, ErrRecordNoOKF) {
			continue
		}
		if err != nil {
			return "", err
		}
		concept, err := semanticParseConcept(document)
		if err != nil {
			return "", err
		}
		kind, _ := concept.fields["type"].(string)
		if conceptType != nil && kind != *conceptType {
			continue
		}
		if tag != nil {
			found := false
			for _, value := range record.Tags {
				if value == *tag {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		item := row{id: record.ID, kind: kind, body: record.Content}
		if value, ok := concept.fields["title"].(string); ok {
			item.title = &value
		}
		if value, ok := concept.fields["description"].(string); ok {
			item.description = &value
		}
		item.status, _ = concept.fields["status"].(string)
		item.stale, _ = concept.fields["stale_after"].(string)
		rows = append(rows, item)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		at, bt := a.id, b.id
		if a.title != nil {
			at = *a.title
		}
		if b.title != nil {
			bt = *b.title
		}
		if at != bt {
			return at < bt
		}
		return a.id < b.id
	})
	var out strings.Builder
	fmt.Fprintf(&out, "# Memory bundle index\n\nBundle: `%s`\n", b.uri())
	if conceptType != nil {
		fmt.Fprintf(&out, "\nType: `%s`\n", *conceptType)
	}
	if tag != nil {
		fmt.Fprintf(&out, "\nTag: `%s`\n", *tag)
	}
	if len(rows) == 0 {
		out.WriteString("\n_No concepts._\n")
		return out.String(), nil
	}
	if conceptType != nil || tag != nil {
		out.WriteByte('\n')
	}
	group := ""
	for _, item := range rows {
		if conceptType == nil && tag == nil && item.kind != group {
			group = item.kind
			fmt.Fprintf(&out, "\n## %s\n\n", group)
		}
		label := item.id
		if item.title != nil {
			label = *item.title
		} else {
			if len(label) > 8 {
				label = label[:8]
			}
		}
		summary := item.body
		if item.description != nil {
			summary = *item.description
		}
		summary = strings.Join(strings.Fields(summary), " ")
		runes := []rune(summary)
		if len(runes) > 160 {
			summary = string(runes[:160]) + "…"
		}
		stale := ""
		if item.stale != "" && item.stale < time.Now().UTC().Format("2006-01-02") {
			stale = ", stale"
		}
		fmt.Fprintf(&out, "- [%s](/memories/%s.md) — %s (`%s%s`)\n", label, item.id, summary, item.status, stale)
	}
	return out.String(), nil
}

// MarshalOKFBundleEntries renders pinned light-XML entry summaries.
func MarshalOKFBundleEntries(entries []OKFBundleEntry) string {
	var out strings.Builder
	for _, e := range entries {
		path := strings.ReplaceAll(e.Path, `"`, `&quot;`)
		fmt.Fprintf(&out, "<result status=\"okf_entry\" path=\"%s\" kind=\"%s\" read_only=\"%t\"/>\n", path, e.Kind, e.ReadOnly)
	}
	return out.String()
}
