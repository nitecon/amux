// Directory listing behavior is adapted from agent-tools v2.0.0
// (Apache-2.0). This Go implementation changes the original Rust source.
package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"

	"github.com/git-pkgs/gitignore"
)

// List renders a directory's immediate entries, directories before files.
func List(ctx context.Context, directory, path string, sizes, all bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if path == "" {
		path = "."
	}
	target, err := checkoutPath(directory, path)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		// Rust's directory iterator reports ERROR_PATH_NOT_FOUND for a
		// missing directory where Go's opening call returns FILE_NOT_FOUND.
		if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(2)) {
			err = syscall.Errno(3)
		}
		return "", directoryError(err)
	}
	type item struct {
		name      string
		dir, link bool
		size      int64
	}
	items := make([]item, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		name := strings.ToValidUTF8(entry.Name(), "\uFFFD")
		if !all && strings.HasPrefix(name, ".") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return "", directoryError(err)
		}
		items = append(items, item{name: name, dir: entry.IsDir(), link: entry.Type()&os.ModeSymlink != 0, size: info.Size()})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].dir != items[j].dir {
			return items[i].dir
		}
		return items[i].name < items[j].name
	})
	var out strings.Builder
	for _, item := range items {
		switch {
		case item.dir:
			fmt.Fprintf(&out, "%s/\n", item.name)
		case item.link:
			fmt.Fprintf(&out, "%s@\n", item.name)
		case sizes:
			fmt.Fprintf(&out, "%s  %s\n", item.name, formatDirectorySize(item.size))
		default:
			fmt.Fprintf(&out, "%s\n", item.name)
		}
	}
	return out.String(), nil
}

func formatDirectorySize(size int64) string {
	switch {
	case size >= 1024*1024*1024:
		return fmt.Sprintf("%.1fG", float64(size)/(1024*1024*1024))
	case size >= 1024*1024:
		return fmt.Sprintf("%.1fM", float64(size)/(1024*1024))
	case size >= 1024:
		return fmt.Sprintf("%.1fK", float64(size)/1024)
	default:
		return fmt.Sprintf("%dB", size)
	}
}

func directoryError(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		message := errno.Error()
		if message != "" {
			message = strings.ToUpper(message[:1]) + message[1:]
		}
		return fmt.Errorf("Error: %s (os error %d)\n", message, errno)
	}
	return fmt.Errorf("Error: %v\n", err)
}

// Tree renders a bounded directory tree. Depth and maxFiles may be zero.
func Tree(ctx context.Context, directory, path string, depth, maxFiles int) (string, error) {
	if depth < 0 || maxFiles < 0 {
		return "", fmt.Errorf("tree depth and maximum files must be non-negative")
	}
	if path == "" {
		path = "."
	}
	root, err := absoluteCheckoutPath(directory, path)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	nameRoot := root
	if runtime.GOOS == "windows" && filepath.VolumeName(path) != "" && !filepath.IsAbs(path) {
		nameRoot = path
	}
	for len(nameRoot) > 0 && os.IsPathSeparator(nameRoot[len(nameRoot)-1]) {
		nameRoot = nameRoot[:len(nameRoot)-1]
	}
	for nameRoot != "" && nameRoot != filepath.VolumeName(nameRoot) && filepath.Base(nameRoot) == "." {
		nameRoot = parentPath(nameRoot)
	}
	name := filepath.Base(nameRoot)
	if name == string(filepath.Separator) || name == ".." || nameRoot == "" {
		name = "."
	}
	fmt.Fprintf(&out, "%s/\n", strings.ToValidUTF8(name, "\uFFFD"))
	// The pinned walker does not attach children to the drive-relative dot
	// root (for example, C:.), even when the directory has entries.
	if runtime.GOOS == "windows" && filepath.VolumeName(path) != "" && path[len(filepath.VolumeName(path)):] == "." {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return out.String(), nil
	}
	children := make(map[string][]os.DirEntry)
	if err := walkCheckout(ctx, root, depth, func(relative string, entry os.DirEntry) {
		parent := filepath.Dir(relative)
		if parent == "." {
			parent = ""
		}
		children[parent] = append(children[parent], entry)
	}); err != nil {
		return "", err
	}
	var render func(string, int)
	render = func(parent string, level int) {
		entries := children[parent]
		sort.SliceStable(entries, func(i, j int) bool {
			if entries[i].IsDir() != entries[j].IsDir() {
				return entries[i].IsDir()
			}
			return entries[i].Name() < entries[j].Name()
		})
		for _, entry := range entries[:min(maxFiles, len(entries))] {
			fmt.Fprintf(&out, "%s%s", strings.Repeat("  ", level), strings.ToValidUTF8(entry.Name(), "\uFFFD"))
			if entry.IsDir() {
				out.WriteByte('/')
			}
			out.WriteByte('\n')
			if entry.IsDir() {
				render(filepath.Join(parent, entry.Name()), level+1)
			}
		}
		if len(entries) > maxFiles {
			fmt.Fprintf(&out, "%s[+%d more]\n", strings.Repeat("  ", level), len(entries)-maxFiles)
		}
	}
	render("", 1)
	return out.String(), nil
}

// walkCheckout visits non-ignored descendants without following symlinks.
// A negative maxDepth walks without a depth limit.
// It is shared by directory views and checkout indexing.
func walkCheckout(ctx context.Context, root string, maxDepth int, visit func(string, os.DirEntry)) error {
	return walkCheckoutWithOptions(ctx, root, maxDepth, checkoutWalkOptions{}, visit)
}

type checkoutWalkOptions struct {
	gitWithoutRepo bool
	globalIgnore   string
	onError        func(string, error)
}

func walkCheckoutWithOptions(ctx context.Context, root string, maxDepth int, options checkoutWalkOptions, visit func(string, os.DirEntry)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if maxDepth == 0 {
		return nil
	}
	// Resolve the selected root before deriving ancestors and child paths.
	// Cleaning its spelling first could select a different symlink/.. target.
	if resolved, err := resolveFilesystemPath(root); err == nil {
		root = resolved
	}
	anchor := filepath.VolumeName(root) + string(filepath.Separator)
	scope := func(path string) string {
		rel, err := filepath.Rel(anchor, path)
		if err != nil || rel == "." {
			return ""
		}
		return filepath.ToSlash(rel)
	}
	ancestors := []string{}
	for dir := root; ; dir = filepath.Dir(dir) {
		ancestors = append(ancestors, dir)
		if filepath.Dir(dir) == dir {
			break
		}
	}
	ignore := gitignore.New("")
	git := gitignore.New("")
	global := gitignore.New("")
	gitRoot := ""
	// Find the nearest repository, then load applicable ancestor rules in order.
	for _, dir := range ancestors {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			gitRoot = dir
			break
		}
	}
	globalScope := root
	if gitRoot != "" {
		globalScope = gitRoot
	}
	if options.globalIgnore != "" {
		global.AddFromFile(options.globalIgnore, scope(globalScope))
	}
	if gitRoot != "" {
		if gitdir := gitCommonDirectory(gitRoot); gitdir != "" {
			git.AddFromFile(filepath.Join(gitdir, "info", "exclude"), scope(gitRoot))
		}
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		dir := ancestors[i]
		ignore.AddFromFile(filepath.Join(dir, ".ignore"), scope(dir))
		if gitRoot != "" && withinDirectory(gitRoot, dir) || options.gitWithoutRepo {
			git.AddFromFile(filepath.Join(dir, ".gitignore"), scope(dir))
		}
	}
	// The selected root is traversed even if an ancestor ignore rule excludes
	// it. MatchDetail checks every ancestor, so explicitly allow those paths;
	// rules matching entries below the selected root remain in force.
	rootScope := scope(root)
	if strings.ContainsAny(rootScope, "\r\n") {
		return fmt.Errorf("checkout path contains a newline")
	}
	escape := strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[", "]", "\\]", " ", "\\ ")
	var allowed strings.Builder
	parts := strings.Split(rootScope, "/")
	for i := range parts {
		if parts[i] != "" {
			fmt.Fprintf(&allowed, "!/%s/\n", escape.Replace(strings.Join(parts[:i+1], "/")))
		}
	}
	for _, matcher := range []*gitignore.Matcher{ignore, git, global} {
		matcher.AddPatterns([]byte(allowed.String()), "")
	}
	var walk func(string, string, int, *gitignore.Matcher, bool) error
	walk = func(dir, relative string, level int, git *gitignore.Matcher, inGit bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if options.onError != nil {
				options.onError(dir, err)
			}
			return nil
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			absolute := filepath.Join(dir, entry.Name())
			matchPath := scope(absolute)
			if entry.IsDir() {
				matchPath += "/"
			}
			result := ignore.MatchDetail(matchPath)
			if !result.Matched {
				result = git.MatchDetail(matchPath)
			}
			if !result.Matched && options.globalIgnore != "" {
				result = global.MatchDetail(matchPath)
			}
			if result.Ignored || !result.Matched && strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			rel := filepath.Join(relative, entry.Name())
			visit(rel, entry)
			if !entry.IsDir() || maxDepth >= 0 && level >= maxDepth {
				continue
			}
			ignore.AddFromFile(filepath.Join(absolute, ".ignore"), scope(absolute))
			childGit := git
			childInGit := inGit
			if _, err := os.Lstat(filepath.Join(absolute, ".git")); err == nil {
				childGit = gitignore.New("")
				childInGit = true
				if common := gitCommonDirectory(absolute); common != "" {
					childGit.AddFromFile(filepath.Join(common, "info", "exclude"), scope(absolute))
				}
			}
			if childInGit || options.gitWithoutRepo {
				childGit.AddFromFile(filepath.Join(absolute, ".gitignore"), scope(absolute))
			}
			if err := walk(absolute, rel, level+1, childGit, childInGit); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(root, "", 1, git, gitRoot != "")
}

func withinDirectory(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func gitCommonDirectory(root string) string {
	marker := filepath.Join(root, ".git")
	info, err := os.Stat(marker)
	if err != nil {
		return ""
	}
	if info.IsDir() {
		return marker
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, "gitdir: ") {
		return ""
	}
	gitdir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir: "))
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(root, gitdir)
	}
	if data, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
		common := strings.TrimSpace(string(data))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitdir, common)
		}
		return filepath.Clean(common)
	}
	return filepath.Clean(gitdir)
}
