package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/nitecon/amux/storage"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// SyncGateway is the existing global gateway skill catalog transport.
type SyncGateway interface {
	ListSkills(context.Context) ([]storage.SkillMeta, error)
	DownloadSkill(context.Context, string) (string, []byte, error)
	UploadSkill(context.Context, string, string, []byte) error
	DeleteSkill(context.Context, string) error
}

const syncArchiveLimit = 2 << 20
const syncExtractLimit = 16 << 20
const syncEntryLimit = 4096

func syncName(raw string) string {
	var b strings.Builder
	dash := false
	for _, c := range cases.Lower(language.Und).String(raw) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteRune(c)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 100 {
		s = strings.Trim(s[:100], "-")
	}
	return s
}
func syncSafeName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\:`) && filepath.IsLocal(name)
}
func syncDigest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
func syncFile(ctx context.Context, p string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, fmt.Errorf("file changed: %s", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, syncExtractLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > syncExtractLimit {
		return nil, fmt.Errorf("file too large")
	}
	return data, nil
}
func syncSource(source, kind string) (string, os.FileInfo, error) {
	if kind != "skill" && kind != "command" && kind != "agent" {
		return "", nil, fmt.Errorf("invalid kind: %s", kind)
	}
	info, err := os.Lstat(source)
	if err != nil {
		return "", nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", nil, fmt.Errorf("symlink source is not supported")
	}
	base := filepath.Base(source)
	if !info.IsDir() {
		if filepath.Ext(base) != ".md" {
			return "", nil, fmt.Errorf("expected .md file")
		}
		base = strings.TrimSuffix(base, ".md")
	}
	name := syncName(base)
	if name == "" {
		return "", nil, fmt.Errorf("empty resource name")
	}
	if kind != "skill" && !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("expected regular markdown file")
	}
	return name, info, nil
}
func syncPayload(ctx context.Context, source, kind string) (string, []byte, error) {
	name, info, err := syncSource(source, kind)
	if err != nil {
		return "", nil, err
	}
	if kind != "skill" {
		data, err := syncFile(ctx, source)
		if err != nil {
			return "", nil, err
		}
		if len(data) == 0 || !utf8.Valid(data) {
			return "", nil, fmt.Errorf("markdown must be nonempty UTF-8")
		}
		if len(data) > syncArchiveLimit {
			return "", nil, fmt.Errorf("resource exceeds upload limit")
		}
		return name, data, nil
	}
	var files []string
	root := source
	if info.IsDir() {
		if _, err := syncFile(ctx, filepath.Join(source, "SKILL.md")); err != nil {
			return "", nil, fmt.Errorf("skill requires regular SKILL.md: %w", err)
		}
		err = filepath.WalkDir(source, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if p == source {
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(source, p)
			if err != nil {
				return err
			}
			files = append(files, rel)
			if len(files) > syncEntryLimit {
				return fmt.Errorf("skill has too many files")
			}
			return nil
		})
		if err != nil {
			return "", nil, err
		}
	} else {
		if !info.Mode().IsRegular() {
			return "", nil, fmt.Errorf("expected regular markdown file")
		}
		root = filepath.Dir(source)
		files = []string{filepath.Base(source)}
	}
	sort.Strings(files)
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	total := 0
	for _, rel := range files {
		data, err := syncFile(ctx, filepath.Join(root, rel))
		if err != nil {
			return "", nil, err
		}
		total += len(data)
		if total > syncExtractLimit {
			return "", nil, fmt.Errorf("skill contents exceed limit")
		}
		w, err := zw.Create(filepath.ToSlash(rel))
		if err != nil {
			return "", nil, err
		}
		if _, err = w.Write(data); err != nil {
			return "", nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return "", nil, err
	}
	if out.Len() > syncArchiveLimit {
		return "", nil, fmt.Errorf("skill exceeds upload limit")
	}
	return name, out.Bytes(), nil
}

// SyncPush packs and uploads one skill, command or agent.
func SyncPush(ctx context.Context, g SyncGateway, directory, source, kind string) (string, error) {
	p, err := checkoutPath(directory, source)
	if err != nil {
		return "", err
	}
	p, err = resolveFilesystemPath(p)
	if err != nil {
		return "", err
	}
	name, data, err := syncPayload(ctx, p, kind)
	if err != nil {
		return "", err
	}
	if err = g.UploadSkill(ctx, name, kind, data); err != nil {
		return "", err
	}
	return fmt.Sprintf("Pushed %s '%s' (%d bytes, checksum: %s)", kind, name, len(data), syncDigest(data)[:12]), nil
}

// SyncList returns the gateway's global catalog, optionally filtered by kind.
func SyncList(ctx context.Context, g SyncGateway, kind string) ([]storage.SkillMeta, error) {
	if kind != "" && kind != "all" && kind != "skill" && kind != "command" && kind != "agent" {
		return nil, fmt.Errorf("invalid kind")
	}
	items, err := g.ListSkills(ctx)
	if err != nil {
		return nil, err
	}
	if kind == "" || kind == "all" {
		return items, nil
	}
	out := make([]storage.SkillMeta, 0)
	for _, item := range items {
		if item.Kind == kind || (kind == "skill" && item.Kind != "command" && item.Kind != "agent") {
			out = append(out, item)
		}
	}
	return out, nil
}
func SyncDelete(ctx context.Context, g SyncGateway, name string) error {
	return g.DeleteSkill(ctx, name)
}

type syncEntry struct {
	name string
	data []byte
}

func syncUnpack(data []byte) ([]syncEntry, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	if len(zr.File) > syncEntryLimit {
		return nil, fmt.Errorf("archive has too many entries")
	}
	entries := make([]syncEntry, 0, len(zr.File))
	seen := map[string]bool{}
	total := int64(0)
	for _, f := range zr.File {
		n := f.Name
		if strings.ContainsAny(n, `\:`) || !fs.ValidPath(strings.TrimSuffix(n, "/")) || !filepath.IsLocal(filepath.FromSlash(strings.TrimSuffix(n, "/"))) {
			return nil, fmt.Errorf("unsafe archive path")
		}
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 || (!mode.IsRegular() && !mode.IsDir()) {
			return nil, fmt.Errorf("unsafe archive entry")
		}
		if mode.IsDir() {
			continue
		}
		if seen[n] {
			return nil, fmt.Errorf("duplicate archive entry")
		}
		seen[n] = true
		if f.UncompressedSize64 > syncExtractLimit {
			return nil, fmt.Errorf("archive exceeds extraction limit")
		}
		total += int64(f.UncompressedSize64)
		if total < 0 || total > syncExtractLimit {
			return nil, fmt.Errorf("archive exceeds extraction limit")
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(r, syncExtractLimit+1))
		closeErr := r.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if uint64(len(body)) != f.UncompressedSize64 {
			return nil, fmt.Errorf("invalid archive size")
		}
		entries = append(entries, syncEntry{n, body})
	}
	for _, entry := range entries {
		for parent := path.Dir(entry.name); parent != "."; parent = path.Dir(parent) {
			if seen[parent] {
				return nil, fmt.Errorf("archive file conflicts with directory")
			}
		}
	}
	return entries, nil
}
func syncWriteTarget(root *os.Root, name string) (string, error) {
	writeName := filepath.FromSlash(name)
	info, err := root.Lstat(writeName)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		rootPath, err := resolveFilesystemPath(root.Name())
		if err != nil {
			return "", err
		}
		targetPath, err := checkoutPath(root.Name(), writeName)
		if err != nil {
			return "", err
		}
		rootPath, err = filepath.Abs(rootPath)
		if err != nil {
			return "", err
		}
		for followed := 0; ; followed++ {
			parent, base := filepath.Split(targetPath)
			if base == "" || base == "." || base == ".." {
				return "", fmt.Errorf("destination link does not name a file")
			}
			physicalParent, err := resolveFilesystemPath(parent)
			if err != nil {
				return "", err
			}
			physicalParent, err = filepath.Abs(physicalParent)
			if err != nil {
				return "", err
			}
			relativeParent, err := filepath.Rel(rootPath, physicalParent)
			if err != nil || !filepath.IsLocal(relativeParent) {
				return "", fmt.Errorf("destination link escapes sync directory")
			}
			writeName = filepath.Join(relativeParent, base)
			info, err := root.Lstat(writeName)
			if os.IsNotExist(err) {
				return writeName, nil
			}
			if err != nil {
				return "", err
			}
			if info.Mode()&os.ModeSymlink == 0 {
				return writeName, nil
			}
			if followed >= 40 {
				return "", fmt.Errorf("too many destination symlinks")
			}
			link, err := root.Readlink(writeName)
			if err != nil {
				return "", err
			}
			targetPath, err = checkoutPath(physicalParent, link)
			if err != nil {
				return "", err
			}
		}
	}
	return writeName, nil
}
func syncWrite(root *os.Root, name, writeName string, data []byte) error {
	dir := path.Dir(name)
	if dir != "." {
		if err := root.MkdirAll(filepath.FromSlash(dir), 0700); err != nil {
			return err
		}
	}
	temp := path.Join(dir, ".amux-sync-"+uuid.NewString())
	f, err := root.OpenFile(filepath.FromSlash(temp), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = root.Remove(filepath.FromSlash(temp))
		return errors.Join(writeErr, closeErr)
	}
	currentTarget, err := syncWriteTarget(root, name)
	if err != nil || currentTarget != writeName {
		_ = root.Remove(filepath.FromSlash(temp))
		return fmt.Errorf("sync destination target changed during write")
	}
	if err := root.Rename(filepath.FromSlash(temp), writeName); err != nil {
		_ = root.Remove(filepath.FromSlash(temp))
		return err
	}
	return nil
}

// SyncPull validates the complete archive before writing beneath destination.
func SyncPull(ctx context.Context, g SyncGateway, directory, name, destination string) (string, error) {
	if !syncSafeName(name) {
		return "", fmt.Errorf("invalid resource name")
	}
	kind, data, err := g.DownloadSkill(ctx, name)
	if err != nil {
		return "", err
	}
	if len(data) > syncArchiveLimit {
		return "", fmt.Errorf("resource exceeds download limit")
	}
	var entries []syncEntry
	switch kind {
	case "command", "agent":
		if !utf8.Valid(data) {
			return "", fmt.Errorf("invalid markdown UTF-8")
		}
		entries = []syncEntry{{name + ".md", data}}
	default:
		entries, err = syncUnpack(data)
		if err != nil {
			return "", err
		}
		for i := range entries {
			entries[i].name = path.Join(name, entries[i].name)
		}
	}
	if destination == "" {
		destination = "."
	}
	dest, err := checkoutPath(directory, destination)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(dest, 0700); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if kind != "command" && kind != "agent" {
		if err := root.MkdirAll(name, 0700); err != nil {
			return "", err
		}
	}
	var written []os.FileInfo
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		writeName, err := syncWriteTarget(root, entry.name)
		if err != nil {
			return "", err
		}
		if existing, err := root.Stat(writeName); err == nil {
			for _, previous := range written {
				if os.SameFile(existing, previous) {
					return "", fmt.Errorf("archive entries alias on destination filesystem")
				}
			}
		} else if !os.IsNotExist(err) {
			return "", err
		}
		if err := syncWrite(root, entry.name, writeName, entry.data); err != nil {
			return "", err
		}
		info, err := root.Stat(writeName)
		if err != nil {
			return "", err
		}
		written = append(written, info)
	}
	outputName := name
	if kind == "command" || kind == "agent" {
		outputName += ".md"
	}
	return fmt.Sprintf("Pulled %s '%s' to %s", kind, name, filepath.Join(dest, outputName)), nil
}

func syncSameArchive(a, b []byte) (bool, error) {
	first, err := syncUnpack(a)
	if err != nil {
		return false, err
	}
	second, err := syncUnpack(b)
	if err != nil {
		return false, err
	}
	if len(first) != len(second) {
		return false, nil
	}
	files := make(map[string][]byte, len(first))
	for _, e := range first {
		files[e.name] = e.data
	}
	for _, e := range second {
		if data, ok := files[e.name]; !ok || !bytes.Equal(data, e.data) {
			return false, nil
		}
	}
	return true, nil
}

// SyncAll pushes changed local entries and pulls remote-only entries. Agent
// files are read from ~/.agentic/agents, falling back to ~/.claude/agents.
func SyncAll(ctx context.Context, g SyncGateway, directory, selected string) (string, error) {
	if selected == "" {
		selected = "."
	}
	dir, err := absoluteCheckoutPath(directory, selected)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	agents := filepath.Join(home, ".agentic", "agents")
	if info, e := os.Stat(agents); e != nil || !info.IsDir() {
		fallback := filepath.Join(home, ".claude", "agents")
		if info, e := os.Stat(fallback); e == nil && info.IsDir() {
			agents = fallback
		}
	}
	type local struct {
		name, kind, path string
	}
	var locals []local
	seen := map[string]bool{}
	seenKind := map[string]string{}
	add := func(p, kind string) error {
		name, _, e := syncSource(p, kind)
		if e != nil {
			return e
		}
		if seen[name] {
			return fmt.Errorf("duplicate local resource name %q", name)
		}
		seen[name] = true
		seenKind[name] = kind
		locals = append(locals, local{name, kind, p})
		return nil
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if info, err := os.Lstat(filepath.Join(p, "SKILL.md")); err == nil && info.Mode().IsRegular() {
			if err = add(p, "skill"); err != nil {
				return "", err
			}
		}
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || filepath.Ext(e.Name()) != ".md" {
			continue
		}
		r, _ := utf8.DecodeRuneInString(e.Name())
		if unicode.IsUpper(r) {
			continue
		}
		name := syncName(strings.TrimSuffix(e.Name(), ".md"))
		if name == "" || (seen[name] && seenKind[name] != "command") {
			continue
		}
		if err = add(filepath.Join(dir, e.Name()), "command"); err != nil {
			return "", err
		}
	}
	if agentEntries, e := os.ReadDir(agents); e == nil {
		for _, entry := range agentEntries {
			if !entry.Type().IsRegular() || filepath.Ext(entry.Name()) != ".md" {
				continue
			}
			name := syncName(strings.TrimSuffix(entry.Name(), ".md"))
			if name == "" || (seen[name] && seenKind[name] != "agent") {
				continue
			}
			if err = add(filepath.Join(agents, entry.Name()), "agent"); err != nil {
				return "", err
			}
		}
	} else if !os.IsNotExist(e) {
		return "", e
	}
	remote, err := g.ListSkills(ctx)
	if err != nil {
		return "", err
	}
	remoteByName := make(map[string]storage.SkillMeta, len(remote))
	for _, item := range remote {
		if _, ok := remoteByName[item.Name]; ok {
			return "", fmt.Errorf("duplicate gateway resource name")
		}
		remoteByName[item.Name] = item
	}
	var lines []string
	var failures []error
	pushed, pulled := 0, 0
	for _, item := range locals {
		if err := ctx.Err(); err != nil {
			return strings.Join(lines, "\n"), err
		}
		name, data, e := syncPayload(ctx, item.path, item.kind)
		if e != nil {
			failures = append(failures, fmt.Errorf("pack %s: %w", item.name, e))
			continue
		}
		if name != item.name {
			failures = append(failures, fmt.Errorf("resource name changed: %s", item.name))
			continue
		}
		previous, exists := remoteByName[item.name]
		needs := !exists || previous.Checksum != syncDigest(data)
		if needs && exists && item.kind == "skill" && previous.Kind != "command" && previous.Kind != "agent" {
			kind, remoteData, e := g.DownloadSkill(ctx, item.name)
			if e != nil {
				failures = append(failures, fmt.Errorf("compare %s: %w", item.name, e))
				continue
			}
			if kind == "command" || kind == "agent" {
				failures = append(failures, fmt.Errorf("resource kind changed: %s", item.name))
				continue
			}
			same, e := syncSameArchive(data, remoteData)
			if e != nil {
				failures = append(failures, fmt.Errorf("compare %s: %w", item.name, e))
				continue
			}
			needs = !same
		}
		if needs {
			if e := g.UploadSkill(ctx, item.name, item.kind, data); e != nil {
				failures = append(failures, fmt.Errorf("push %s: %w", item.name, e))
				continue
			}
			pushed++
			lines = append(lines, fmt.Sprintf("pushed %s '%s'", item.kind, item.name))
		}
	}
	sort.Slice(remote, func(i, j int) bool { return remote[i].Name < remote[j].Name })
	for _, item := range remote {
		if seen[item.Name] {
			continue
		}
		dest := dir
		if item.Kind == "agent" {
			dest = agents
		}
		out, e := SyncPull(ctx, g, dir, item.Name, dest)
		if e != nil {
			failures = append(failures, fmt.Errorf("pull %s: %w", item.Name, e))
			continue
		}
		pulled++
		lines = append(lines, out)
	}
	lines = append(lines, fmt.Sprintf("Sync complete: %d pushed, %d pulled.", pushed, pulled))
	return strings.Join(lines, "\n"), errors.Join(failures...)
}
