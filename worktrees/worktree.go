package worktrees

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	projectid "github.com/nitecon/amux/identity/project"
)

// HistoryLimit is the number of commits one ReadHistory call returns at most.
const HistoryLimit = 1000

// historyOutputLimit bounds the Git output of one history or commit read.
const historyOutputLimit = 4 << 20

// Ref is a branch, remote branch or tag and the commit it points to.
type Ref struct {
	Name   string // short name, such as main, origin/main or v1.2.3
	Full   string // full name, such as refs/heads/main
	Commit string
}

// FileChange is one changed path and its Git status letters. A rename or
// copy also names the path it came from.
type FileChange struct {
	Status string
	Path   string
	From   string
}

// Repository is a read-only snapshot of a checkout's references and
// uncommitted changes.
type Repository struct {
	Head        string // full name of the checked-out ref, HEAD when detached, empty when unborn
	HeadCommit  string
	Default     string // full name of the default branch
	Branches    []Ref
	RemoteNames []string // configured remotes, fetched or not
	Remotes     []Ref
	Tags        []Ref
	Changes     []FileChange
}

// Commit is one line of history.
type Commit struct {
	Hash           string
	Parents        []string
	Committer      string
	CommitterEmail string
	Committed      time.Time
	Subject        string
}

// CommitDetail is a commit with its full message and changed files.
type CommitDetail struct {
	Commit
	Author      string
	AuthorEmail string
	Authored    time.Time
	Message     string
	Files       []FileChange
	Insertions  int
	Deletions   int
}

const refFormat = "--format=%(refname)%09%(objectname)%09%(*objectname)%09%(HEAD)%09%(symref)"

// ReadRepository observes the checkout's branches, remote branches, tags,
// default branch and uncommitted changes without contacting a remote.
func (w *Worktrees) ReadRepository(ctx context.Context) (Repository, error) {
	checkout, err := projectid.ResolveCheckout(ctx, w.directory)
	if err != nil {
		return Repository{}, err
	}
	directory := checkout.Directory
	branches, err := projectid.ObserveGitOutput(ctx, historyOutputLimit, directory, "for-each-ref", refFormat, "refs/heads", "refs/remotes")
	if err != nil {
		return Repository{}, err
	}
	tags, err := projectid.ObserveGitOutput(ctx, historyOutputLimit, directory, "for-each-ref", "--sort=-version:refname", refFormat, "refs/tags")
	if err != nil {
		return Repository{}, err
	}
	changes, err := projectid.ObserveGitOutput(ctx, historyOutputLimit, directory, "-c", "core.fsmonitor=false", "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return Repository{}, err
	}
	// Both fail on an ordinary checkout: HEAD on an unborn branch, and the
	// remote default when origin never advertised one.
	head, err := w.readGit(ctx, directory, "rev-parse", "--verify", "--quiet", "HEAD")
	if projectid.IsGitContextError(err) {
		return Repository{}, err
	}
	remoteDefault, err := w.readGit(ctx, directory, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	if projectid.IsGitContextError(err) {
		return Repository{}, err
	}
	remotes, err := projectid.ObserveGitOutput(ctx, historyOutputLimit, directory, "remote")
	if err != nil {
		return Repository{}, err
	}
	repo := parseRefs(branches + tags)
	repo.RemoteNames = strings.Fields(remotes)
	repo.HeadCommit = strings.TrimSpace(head)
	if repo.Head == "" && repo.HeadCommit != "" {
		repo.Head = "HEAD"
		repo.Branches = append([]Ref{{Name: "HEAD (detached)", Full: "HEAD", Commit: repo.HeadCommit}}, repo.Branches...)
	}
	repo.Default = defaultRef(repo, strings.TrimSpace(remoteDefault))
	repo.Changes = parseStatus(changes)
	return repo, nil
}

// parseRefs reads for-each-ref output in refFormat. A tag points to the commit
// it was peeled to. A symbolic remote ref, such as origin/HEAD, only names
// another branch and is left out; a real branch whose name ends in /HEAD stays.
func parseRefs(output string) Repository {
	var repo Repository
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Split(strings.TrimSuffix(line, "\r"), "\t")
		if len(fields) != 5 {
			continue
		}
		ref := Ref{Full: fields[0], Commit: fields[1]}
		if fields[2] != "" {
			ref.Commit = fields[2]
		}
		switch {
		case strings.HasPrefix(ref.Full, "refs/heads/"):
			ref.Name = strings.TrimPrefix(ref.Full, "refs/heads/")
			repo.Branches = append(repo.Branches, ref)
			if fields[3] == "*" {
				repo.Head = ref.Full
			}
		case strings.HasPrefix(ref.Full, "refs/remotes/"):
			ref.Name = strings.TrimPrefix(ref.Full, "refs/remotes/")
			if fields[4] == "" {
				repo.Remotes = append(repo.Remotes, ref)
			}
		case strings.HasPrefix(ref.Full, "refs/tags/"):
			ref.Name = strings.TrimPrefix(ref.Full, "refs/tags/")
			repo.Tags = append(repo.Tags, ref)
		}
	}
	return repo
}

// defaultRef picks the default branch: the local branch origin's HEAD names,
// then that remote branch, then main, master, the checked-out branch and the
// first branch.
func defaultRef(repo Repository, remoteDefault string) string {
	has := func(refs []Ref, full string) bool {
		for _, ref := range refs {
			if ref.Full == full {
				return true
			}
		}
		return false
	}
	if name, ok := strings.CutPrefix(remoteDefault, "refs/remotes/origin/"); ok {
		if has(repo.Branches, "refs/heads/"+name) {
			return "refs/heads/" + name
		}
		if has(repo.Remotes, remoteDefault) {
			return remoteDefault
		}
	}
	for _, full := range []string{"refs/heads/main", "refs/heads/master", repo.Head} {
		if full != "" && has(repo.Branches, full) {
			return full
		}
	}
	if len(repo.Branches) > 0 {
		return repo.Branches[0].Full
	}
	return ""
}

// gitPath undoes the quoting Git applies to a path with spaces or bytes
// outside printable ASCII when it lists the path on a line.
func gitPath(listed string) string {
	if strings.HasPrefix(listed, "\"") {
		if path, err := strconv.Unquote(listed); err == nil {
			return path
		}
	}
	return listed
}

// parseStatus reads `git status --porcelain -z` output: entries end in NUL and
// name paths as they are, and a rename or copy is followed by an entry of its
// own for the path it came from.
func parseStatus(output string) []FileChange {
	var changes []FileChange
	entries := strings.Split(output, "\x00")
	for i := 0; i < len(entries); i++ {
		entry := entries[i]
		if len(entry) < 4 {
			continue
		}
		change := FileChange{Status: strings.TrimSpace(entry[:2]), Path: entry[3:]}
		if strings.ContainsAny(change.Status, "RC") && i+1 < len(entries) {
			i++
			change.From = entries[i]
		}
		changes = append(changes, change)
	}
	return changes
}

const commitFormat = "%H%x1f%P%x1f%cn%x1f%ce%x1f%ct%x1f%s"

// ReadHistory returns up to HistoryLimit commits reachable from a commit,
// children before parents, after skipping the newest skip commits. A full
// batch means older commits may follow. Reading by commit hash keeps every
// batch on the same history while a branch moves.
func (w *Worktrees) ReadHistory(ctx context.Context, tip string, skip int) ([]Commit, error) {
	if !isHash(tip) {
		return nil, errors.New("history needs a commit hash")
	}
	output, err := projectid.ObserveGitOutput(ctx, historyOutputLimit, w.directory, "log", "--skip="+strconv.Itoa(max(skip, 0)), "-n", strconv.Itoa(HistoryLimit), "--topo-order", "--format="+commitFormat+"%x1e", tip, "--")
	if err != nil {
		return nil, err
	}
	var commits []Commit
	for _, record := range strings.Split(output, "\x1e") {
		if commit, ok := parseCommit(strings.TrimLeft(record, "\r\n")); ok {
			commits = append(commits, commit)
		}
	}
	return commits, nil
}

func isHash(revision string) bool {
	return revision != "" && strings.Trim(revision, "0123456789abcdef") == ""
}

// parseCommit reads one record in commitFormat. Fields after the subject are
// ignored.
func parseCommit(record string) (Commit, bool) {
	fields := strings.Split(record, "\x1f")
	if len(fields) < 6 || fields[0] == "" {
		return Commit{}, false
	}
	return Commit{Hash: fields[0], Parents: strings.Fields(fields[1]), Committer: fields[2], CommitterEmail: fields[3], Committed: unixTime(fields[4]), Subject: fields[5]}, true
}

func unixTime(seconds string) time.Time {
	value, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(value, 0)
}

// ReadCommit returns a commit's author, committer, message and the files it
// changed. A merge lists its changes against the first parent.
func (w *Worktrees) ReadCommit(ctx context.Context, hash string) (CommitDetail, error) {
	if !isHash(hash) {
		return CommitDetail{}, errors.New("commit needs a hash")
	}
	output, err := projectid.ObserveGitOutput(ctx, historyOutputLimit, w.directory, "show", "--format="+commitFormat+"%x1f%an%x1f%ae%x1f%at%x1f%B%x1e", "--raw", "--numstat", "--diff-merges=first-parent", hash, "--")
	if err != nil {
		return CommitDetail{}, err
	}
	return parseCommitDetail(output)
}

// parseCommitDetail reads ReadCommit's output: one record in commitFormat
// extended with the author and message, then raw and numstat lines.
func parseCommitDetail(output string) (CommitDetail, error) {
	record, files, _ := strings.Cut(output, "\x1e")
	fields := strings.SplitN(record, "\x1f", 10)
	commit, ok := parseCommit(record)
	if !ok || len(fields) != 10 {
		return CommitDetail{}, errors.New("cannot read commit")
	}
	detail := CommitDetail{Commit: commit, Author: fields[6], AuthorEmail: fields[7], Authored: unixTime(fields[8]), Message: strings.TrimSpace(fields[9])}
	for _, line := range strings.Split(files, "\n") {
		columns := strings.Split(strings.TrimSuffix(line, "\r"), "\t")
		if len(columns) < 2 {
			continue
		}
		if !strings.HasPrefix(columns[0], ":") {
			// A binary file counts "-" for both.
			added, _ := strconv.Atoi(columns[0])
			deleted, _ := strconv.Atoi(columns[1])
			detail.Insertions += added
			detail.Deletions += deleted
			continue
		}
		status := columns[0][strings.LastIndex(columns[0], " ")+1:]
		if status == "" {
			continue
		}
		change := FileChange{Status: status[:1], Path: gitPath(columns[len(columns)-1])}
		if len(columns) > 2 {
			change.From = gitPath(columns[1])
		}
		detail.Files = append(detail.Files, change)
	}
	return detail, nil
}

// ReadFileDiff returns the patch of one changed file: what a commit changed
// in it or, without a commit, what the checkout changed since HEAD, or since
// nothing before the first commit. A merge
// is compared with its first parent, and an untracked file reads as added.
func (w *Worktrees) ReadFileDiff(ctx context.Context, commit string, change FileChange) (string, error) {
	if commit != "" && !isHash(commit) {
		return "", errors.New("diff needs a commit hash")
	}
	checkout, err := projectid.ResolveCheckout(ctx, w.directory)
	if err != nil {
		return "", err
	}
	base := []string{"-c", "core.fsmonitor=false", "-c", "core.quotePath=false"}
	// The patch keeps one shape whatever the checkout configures: a/ and b/
	// before the paths, and a listed rename or copy found again as one.
	options := []string{"--patch", "--no-color", "--no-ext-diff", "--no-textconv", "--src-prefix=a/", "--dst-prefix=b/"}
	if strings.HasPrefix(change.Status, "C") {
		options = append(options, "--find-copies")
	} else if change.From != "" {
		options = append(options, "--find-renames")
	}
	// Both paths of a rename are needed to show it as one. A path names the
	// file alone: when a directory took the file's place, or the reverse, what
	// lies under that name is another change.
	// A rename into or out of a directory named like the file has one path
	// under the other, so nothing can be left out by path; its patch is picked
	// from those Git returns instead.
	nested := change.From != "" && (strings.HasPrefix(change.Path, change.From+"/") || strings.HasPrefix(change.From, change.Path+"/"))
	var paths []string
	for _, path := range []string{change.Path, change.From} {
		if path == "" {
			continue
		}
		paths = append(paths, ":(literal)"+path)
		if !nested {
			paths = append(paths, ":(exclude,literal)"+path+"/")
		}
	}
	switch {
	case commit != "":
		base = append(append(append(base, "show", "--format=", "--diff-merges=first-parent"), options...), commit, "--")
	case change.Status == "??":
		return untrackedDiff(checkout.Directory, change.Path)
	default:
		// Before the first commit the checkout is compared with an empty tree.
		against := "HEAD"
		if _, err := projectid.ObserveGit(ctx, checkout.Directory, "rev-parse", "--verify", "--quiet", "HEAD"); err != nil {
			if projectid.IsGitContextError(err) {
				return "", err
			}
			empty, err := projectid.ObserveGit(ctx, checkout.Directory, "hash-object", "-t", "tree", "--stdin")
			if err != nil {
				return "", err
			}
			against = strings.TrimSpace(empty)
		}
		base = append(append(append(base, "diff"), options...), against, "--")
	}
	output, err := projectid.ObserveGitOutput(ctx, historyOutputLimit, checkout.Directory, append(base, paths...)...)
	// Naming a source also brings in what else happened to it, such as an
	// edit to a file that was copied, so the patch for the pair is picked out.
	if err != nil || change.From == "" {
		return output, err
	}
	if patch := filePatch(output, change.From, change.Path); patch != "" {
		return patch, nil
	}
	// Git may no longer pair the two, as when a renamed file was rewritten
	// after it was staged. The file then shows as added and, for a rename,
	// its source as removed; a copy's source is another row's change.
	patch := filePatch(output, change.Path, change.Path)
	if !strings.HasPrefix(change.Status, "C") {
		patch += filePatch(output, change.From, change.From)
	}
	return patch, nil
}

// filePatch returns the patch among several that takes one path to another.
func filePatch(patches, from, to string) string {
	header := gitQuote("a/"+from) + " " + gitQuote("b/"+to) + "\n"
	for _, patch := range strings.Split("\n"+patches, "\ndiff --git ") {
		if strings.HasPrefix(patch+"\n", header) {
			return "diff --git " + strings.TrimSuffix(patch, "\n") + "\n"
		}
	}
	return ""
}

// gitQuote writes a path the way Git does in a patch header when it leaves
// bytes outside ASCII alone: quoted only when it holds a quote, a backslash or
// a control character.
func gitQuote(path string) string {
	const named = "\a\b\t\n\v\f\r\"\\"
	var quoted strings.Builder
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch at := strings.IndexByte(named, c); {
		case at >= 0:
			quoted.WriteByte('\\')
			quoted.WriteByte("abtnvfr\"\\"[at])
		case c < 0x20 || c == 0x7f:
			quoted.WriteString("\\" + string([]byte{'0' + c>>6, '0' + c>>3&7, '0' + c&7}))
		default:
			quoted.WriteByte(c)
		}
	}
	if quoted.Len() == len(path) {
		return path
	}
	return "\"" + quoted.String() + "\""
}

// untrackedDiff renders a file Git does not track yet as a patch adding it.
func untrackedDiff(directory, path string) (string, error) {
	name := filepath.Join(directory, filepath.FromSlash(path))
	info, err := os.Lstat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("only an untracked regular file has a diff")
	}
	if info.Size() > historyOutputLimit {
		return "", projectid.ErrGitOutputLimit
	}
	content, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	// Like Git, the header quotes a name that would not stay on its line.
	name = "b/" + path
	if strings.ContainsAny(name, "\"\\\t\r\n") {
		name = strconv.Quote(name)
	}
	header := "new file\n--- /dev/null\n+++ " + name + "\n"
	if len(content) == 0 {
		return header, nil
	}
	if bytes.IndexByte(content, 0) >= 0 {
		return header + "Binary file\n", nil
	}
	text, ending := strings.CutSuffix(string(content), "\n")
	lines := strings.Split(text, "\n")
	patch := header + "@@ -0,0 +1," + strconv.Itoa(len(lines)) + " @@\n+" + strings.Join(lines, "\n+") + "\n"
	if !ending {
		patch += "\\ No newline at end of file\n"
	}
	return patch, nil
}
