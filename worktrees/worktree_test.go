package worktrees

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	projectid "github.com/nitecon/amux/identity/project"
)

func TestParseRefs(t *testing.T) {
	tests := []struct {
		name, output string
		want         Repository
	}{
		{name: "empty repository"},
		{
			name: "branches remotes and tags",
			output: "refs/heads/feature\taa\t\t \t\r\nrefs/heads/main\tbb\t\t*\t\nrefs/remotes/origin/HEAD\tbb\t\t \trefs/remotes/origin/main\n" +
				"refs/remotes/origin/main\tbb\t\t \t\nrefs/remotes/origin/release/HEAD\tee\t\t \t\nrefs/tags/v1.1.0\ttag\tcc\t \t\nrefs/tags/v1.0.0\tdd\t\t \t\nmalformed\n",
			want: Repository{
				Head:     "refs/heads/main",
				Branches: []Ref{{Name: "feature", Full: "refs/heads/feature", Commit: "aa"}, {Name: "main", Full: "refs/heads/main", Commit: "bb"}},
				Remotes:  []Ref{{Name: "origin/main", Full: "refs/remotes/origin/main", Commit: "bb"}, {Name: "origin/release/HEAD", Full: "refs/remotes/origin/release/HEAD", Commit: "ee"}},
				Tags:     []Ref{{Name: "v1.1.0", Full: "refs/tags/v1.1.0", Commit: "cc"}, {Name: "v1.0.0", Full: "refs/tags/v1.0.0", Commit: "dd"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseRefs(tt.output); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseRefs(%q)\n Recv: %#v\n Want %#v", tt.output, got, tt.want)
			}
		})
	}
}

func TestDefaultRef(t *testing.T) {
	branch := func(names ...string) []Ref {
		var refs []Ref
		for _, name := range names {
			refs = append(refs, Ref{Name: name, Full: "refs/heads/" + name})
		}
		return refs
	}
	remote := []Ref{{Name: "origin/trunk", Full: "refs/remotes/origin/trunk"}}
	tests := []struct {
		name, remoteDefault string
		repo                Repository
		want                string
	}{
		{name: "local branch of the remote default", remoteDefault: "refs/remotes/origin/trunk", repo: Repository{Branches: branch("main", "trunk"), Remotes: remote}, want: "refs/heads/trunk"},
		{name: "remote default without a local branch", remoteDefault: "refs/remotes/origin/trunk", repo: Repository{Branches: branch("main"), Remotes: remote}, want: "refs/remotes/origin/trunk"},
		{name: "main without a remote default", repo: Repository{Branches: branch("feature", "main", "master")}, want: "refs/heads/main"},
		{name: "master without main", repo: Repository{Branches: branch("feature", "master")}, want: "refs/heads/master"},
		{name: "checked-out branch", repo: Repository{Head: "refs/heads/work", Branches: branch("feature", "work")}, want: "refs/heads/work"},
		{name: "first branch when detached", repo: Repository{Head: "HEAD", Branches: branch("feature", "work")}, want: "refs/heads/feature"},
		{name: "no branches"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := defaultRef(tt.repo, tt.remoteDefault); got != tt.want {
				t.Errorf("defaultRef(%q)\n Recv: %#v\n Want %#v", tt.remoteDefault, got, tt.want)
			}
		})
	}
}

func TestParseStatus(t *testing.T) {
	tests := []struct {
		name, output string
		want         []FileChange
	}{
		{name: "clean"},
		{name: "staged unstaged and untracked", output: "M  staged.go\x00 M unstaged.go\x00?? new file.txt\x00R  new.go\x00old.go\x00", want: []FileChange{
			{Status: "M", Path: "staged.go"}, {Status: "M", Path: "unstaged.go"}, {Status: "??", Path: "new file.txt"}, {Status: "R", Path: "new.go", From: "old.go"},
		}},
		{name: "arrows quotes and line breaks inside names", output: " M a -> b.txt\x00R  new\nname.go\x00old\" -> x.go\x00?? café \"q\".txt\x00", want: []FileChange{
			{Status: "M", Path: "a -> b.txt"}, {Status: "R", Path: "new\nname.go", From: "old\" -> x.go"}, {Status: "??", Path: "café \"q\".txt"},
		}},
		{name: "rename without its source", output: "R  new.go\x00", want: []FileChange{{Status: "R", Path: "new.go"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseStatus(tt.output); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseStatus(%q)\n Recv: %#v\n Want %#v", tt.output, got, tt.want)
			}
		})
	}
}

func TestParseCommitDetail(t *testing.T) {
	commit := Commit{Hash: "aa", Parents: []string{"bb", "cc"}, Committer: "Ada", CommitterEmail: "ada@example.test", Committed: time.Unix(100, 0), Subject: "Subject"}
	header := "aa\x1fbb cc\x1fAda\x1fada@example.test\x1f100\x1fSubject\x1fBob\x1fbob@example.test\x1f200\x1f"
	tests := []struct {
		name, output string
		want         CommitDetail
		wantErr      bool
	}{
		{name: "missing commit record", output: "not a commit", wantErr: true},
		{name: "commit without files", output: header + "Subject\n\x1e\n", want: CommitDetail{
			Commit: commit, Author: "Bob", AuthorEmail: "bob@example.test", Authored: time.Unix(200, 0), Message: "Subject",
		}},
		{
			name: "changed renamed and binary files",
			output: header + "Subject\n\nBody with \x1f separator\n\x1e\n\n:100644 100644 1111 2222 M\tmain.go\r\n:000000 100644 0000 3333 A\tadded.go\n" +
				":100644 100644 4444 4444 R100\told.go\tnew.go\n:100644 100644 5555 6666 M\tlogo.png\n:100644 100644 7777 8888 M\t\"caf\\303\\251.txt\"\n3\t1\tmain.go\n10\t0\tadded.go\n0\t0\told.go => new.go\n-\t-\tlogo.png\n",
			want: CommitDetail{
				Commit: commit, Author: "Bob", AuthorEmail: "bob@example.test", Authored: time.Unix(200, 0), Message: "Subject\n\nBody with \x1f separator",
				Files:      []FileChange{{Status: "M", Path: "main.go"}, {Status: "A", Path: "added.go"}, {Status: "R", Path: "new.go", From: "old.go"}, {Status: "M", Path: "logo.png"}, {Status: "M", Path: "café.txt"}},
				Insertions: 13, Deletions: 1,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCommitDetail(tt.output)
			if (err != nil) != tt.wantErr || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseCommitDetail(%q)\n Recv: %#v, %v\n Want %#v, error %v", tt.output, got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestReadHistoryAndCommitRejectUnsafeRevisions(t *testing.T) {
	tests := []struct{ name, revision string }{
		{name: "empty", revision: ""},
		{name: "option", revision: "--output=/tmp/out"},
		{name: "reference name", revision: "refs/heads/main"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := New(t.TempDir())
			if _, err := w.ReadHistory(t.Context(), tt.revision, 0); err == nil {
				t.Errorf("ReadHistory(%q)\n Recv: %#v\n Want %#v", tt.revision, err, "error")
			}
			if _, err := w.ReadCommit(t.Context(), tt.revision); err == nil {
				t.Errorf("ReadCommit(%q)\n Recv: %#v\n Want %#v", tt.revision, err, "error")
			}
			if _, err := w.ReadFileDiff(t.Context(), tt.revision, FileChange{Status: "M", Path: "file"}); err == nil {
				t.Errorf("ReadFileDiff(%q)\n Recv: %#v\n Want %#v", tt.revision, err, "error")
			}
		})
	}
}

func TestReadRepositoryHistoryAndCommit(t *testing.T) {
	requireGitIntegration(t)
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	fixtureGit(t, dir, "init", "--quiet", "-b", "main")
	fixtureGit(t, dir, "config", "user.name", "Fixture")
	fixtureGit(t, dir, "config", "user.email", "fixture@example.test")
	write("base.txt", "one\n")
	fixtureGit(t, dir, "add", "base.txt")
	fixtureGit(t, dir, "commit", "--quiet", "-m", "base")
	fixtureGit(t, dir, "tag", "-a", "v1.0.0", "-m", "release")
	fixtureGit(t, dir, "checkout", "--quiet", "-b", "feature")
	write("feature.txt", "feature\n")
	fixtureGit(t, dir, "add", "feature.txt")
	fixtureGit(t, dir, "commit", "--quiet", "-m", "feature", "-m", "Feature body")
	fixtureGit(t, dir, "checkout", "--quiet", "main")
	write("base.txt", "one\ntwo\n")
	fixtureGit(t, dir, "commit", "--quiet", "-am", "main change")
	fixtureGit(t, dir, "merge", "--quiet", "--no-ff", "-m", "merge feature", "feature")
	write("untracked.txt", "x")
	fixtureGit(t, dir, "remote", "add", "backup", "https://example.test/backup.git")
	// origin/HEAD is an alias of origin/main; origin/release/HEAD is a branch.
	fixtureGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	fixtureGit(t, dir, "update-ref", "refs/remotes/origin/release/HEAD", "HEAD")
	fixtureGit(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")

	w := New(dir)
	repo, err := w.ReadRepository(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if repo.Head != "refs/heads/main" || repo.Default != "refs/heads/main" || len(repo.Branches) != 2 || len(repo.Tags) != 1 || !reflect.DeepEqual(repo.RemoteNames, []string{"backup"}) ||
		len(repo.Remotes) != 2 || repo.Remotes[0].Name != "origin/main" || repo.Remotes[1].Name != "origin/release/HEAD" ||
		!reflect.DeepEqual(repo.Changes, []FileChange{{Status: "??", Path: "untracked.txt"}}) {
		t.Fatalf("repository = %+v", repo)
	}
	history, err := w.ReadHistory(t.Context(), repo.HeadCommit, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 4 || history[0].Subject != "merge feature" || len(history[0].Parents) != 2 || history[0].Hash != repo.HeadCommit ||
		history[3].Subject != "base" || history[3].Hash != repo.Tags[0].Commit || history[0].Committer != "Fixture" || history[0].Committed.IsZero() {
		t.Fatalf("history = %+v", history)
	}
	merge, err := w.ReadCommit(t.Context(), history[0].Hash)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(merge.Files, []FileChange{{Status: "A", Path: "feature.txt"}}) || merge.Insertions != 1 || merge.Author != "Fixture" {
		t.Fatalf("merge detail = %+v", merge)
	}
	if older, err := w.ReadHistory(t.Context(), repo.HeadCommit, 3); err != nil || len(older) != 1 || older[0].Subject != "base" {
		t.Fatalf("skipped history = %+v, %v", older, err)
	}
	feature, err := w.ReadHistory(t.Context(), repo.Branches[0].Commit, 0)
	if err != nil || len(feature) != 2 {
		t.Fatalf("feature history = %+v, %v", feature, err)
	}
	detail, err := w.ReadCommit(t.Context(), feature[0].Hash)
	if err != nil || detail.Message != "feature\n\nFeature body" || detail.AuthorEmail != "fixture@example.test" {
		t.Fatalf("feature detail = %+v, %v", detail, err)
	}

	write("base.txt", "one\nthree\n")
	// A committed file with a quoted name is changed and renamed, and a new
	// directory holds an untracked file.
	write("with space.txt", "old\n")
	write("café.txt", "old\n")
	// Windows file names cannot hold a quote or an angle bracket.
	odd := "old\" -> x.txt"
	if runtime.GOOS == "windows" {
		odd = "old - x.txt"
	}
	write(odd, "quoted\n")
	fixtureGit(t, dir, "add", "with space.txt", "café.txt", odd)
	fixtureGit(t, dir, "commit", "--quiet", "-m", "quoted names")
	named, err := projectid.ObserveGit(t.Context(), dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	committed, err := w.ReadCommit(t.Context(), strings.TrimSpace(named))
	if err != nil || !reflect.DeepEqual(committed.Files, []FileChange{{Status: "A", Path: "café.txt"}, {Status: "A", Path: odd}, {Status: "A", Path: "with space.txt"}}) {
		t.Fatalf("quoted commit = %+v, %v", committed.Files, err)
	}
	write("with space.txt", "new\n")
	fixtureGit(t, dir, "mv", "café.txt", "thé noir.txt")
	fixtureGit(t, dir, "mv", odd, "new.txt")
	if err := os.Mkdir(filepath.Join(dir, "new folder"), 0700); err != nil {
		t.Fatal(err)
	}
	write("new folder/inner file.txt", "inner\n")
	pending, err := w.ReadRepository(t.Context())
	wantPending := []FileChange{{Status: "M", Path: "base.txt"}, {Status: "R", Path: "new.txt", From: odd}, {Status: "R", Path: "thé noir.txt", From: "café.txt"}, {Status: "M", Path: "with space.txt"},
		{Status: "??", Path: "new folder/inner file.txt"}, {Status: "??", Path: "untracked.txt"}}
	if err != nil || !reflect.DeepEqual(pending.Changes, wantPending) {
		t.Fatalf("pending changes\n Recv: %#v, %v\n Want %#v", pending.Changes, err, wantPending)
	}
	diffs := []struct {
		name, commit string
		change       FileChange
		want         string
	}{
		{name: "file a merge brought in", commit: merge.Hash, change: merge.Files[0], want: "@@ -0,0 +1 @@\n+feature\n"},
		{name: "uncommitted change", change: FileChange{Status: "M", Path: "base.txt"}, want: "@@ -1,2 +1,2 @@\n one\n-two\n+three\n"},
		{name: "untracked file", change: repo.Changes[0], want: "+++ b/untracked.txt\n@@ -0,0 +1,1 @@\n+x\n\\ No newline at end of file\n"},
		{name: "committed file with a non-ASCII name", commit: committed.Hash, change: committed.Files[0], want: "@@ -0,0 +1 @@\n+old\n"},
		{name: "committed file with a space", commit: committed.Hash, change: committed.Files[2], want: "@@ -0,0 +1 @@\n+old\n"},
		{name: "committed file with a quote and an arrow", commit: committed.Hash, change: committed.Files[1], want: "@@ -0,0 +1 @@\n+quoted\n"},
		{name: "uncommitted rename from a quote and an arrow", change: pending.Changes[1], want: "rename from " + gitQuote(odd) + "\nrename to new.txt\n"},
		{name: "uncommitted file with a space", change: pending.Changes[3], want: "@@ -1 +1 @@\n-old\n+new\n"},
		{name: "uncommitted rename", change: pending.Changes[2], want: "rename from café.txt\nrename to thé noir.txt\n"},
		{name: "untracked file in a new directory", change: pending.Changes[4], want: "+++ b/new folder/inner file.txt\n@@ -0,0 +1,1 @@\n+inner\n"},
	}
	for _, tt := range diffs {
		t.Run(tt.name, func(t *testing.T) {
			got, err := w.ReadFileDiff(t.Context(), tt.commit, tt.change)
			if err != nil || !strings.HasSuffix(got, tt.want) {
				t.Errorf("ReadFileDiff(%q, %+v)\n Recv: %#v, %v\n Want %#v", tt.commit, tt.change, got, err, tt.want)
			}
		})
	}
	fixtureGit(t, dir, "reset", "--quiet", "--hard", merge.Hash)
	if err := os.RemoveAll(filepath.Join(dir, "new folder")); err != nil {
		t.Fatal(err)
	}

	fixtureGit(t, dir, "checkout", "--quiet", "--detach", feature[0].Hash)
	repo, err = w.ReadRepository(t.Context())
	if err != nil || repo.Head != "HEAD" || repo.Branches[0].Full != "HEAD" || repo.Branches[0].Commit != feature[0].Hash {
		t.Fatalf("detached repository = %+v, %v", repo, err)
	}
	if detached, err := w.ReadHistory(t.Context(), repo.HeadCommit, 0); err != nil || len(detached) != 2 {
		t.Fatalf("detached history = %+v, %v", detached, err)
	}
}

func TestReadFileDiffOfAFileReplacedByADirectory(t *testing.T) {
	requireGitIntegration(t)
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "--quiet", "-b", "main")
	fixtureGit(t, dir, "config", "user.name", "Fixture")
	fixtureGit(t, dir, "config", "user.email", "fixture@example.test")
	if err := os.WriteFile(filepath.Join(dir, "item"), []byte("file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, dir, "add", "item")
	fixtureGit(t, dir, "commit", "--quiet", "-m", "file")
	fixtureGit(t, dir, "rm", "--quiet", "item")
	if err := os.Mkdir(filepath.Join(dir, "item"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "item", "child"), []byte("child\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, dir, "add", "item/child")
	w := New(dir)
	removed, added := FileChange{Status: "D", Path: "item"}, FileChange{Status: "A", Path: "item/child"}
	pending, err := w.ReadRepository(t.Context())
	if err != nil || !reflect.DeepEqual(pending.Changes, []FileChange{removed, added}) {
		t.Fatalf("pending changes = %+v, %v", pending.Changes, err)
	}
	read := func(commit string, change FileChange) string {
		t.Helper()
		diff, err := w.ReadFileDiff(t.Context(), commit, change)
		if err != nil {
			t.Fatal(err)
		}
		return diff
	}
	pendingRemoved, pendingAdded := read("", removed), read("", added)
	fixtureGit(t, dir, "commit", "--quiet", "-m", "directory")
	head, err := projectid.ObserveGit(t.Context(), dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.TrimSpace(head)
	tests := []struct {
		name, diff, want string
	}{
		{name: "pending removed file", diff: pendingRemoved, want: "@@ -1 +0,0 @@\n-file\n"},
		{name: "pending file in the directory", diff: pendingAdded, want: "@@ -0,0 +1 @@\n+child\n"},
		{name: "committed removed file", diff: read(commit, removed), want: "@@ -1 +0,0 @@\n-file\n"},
		{name: "committed file in the directory", diff: read(commit, added), want: "@@ -0,0 +1 @@\n+child\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if strings.Count(tt.diff, "diff --git ") != 1 || !strings.HasSuffix(tt.diff, tt.want) {
				t.Errorf("ReadFileDiff\n Recv: %#v\n Want one patch ending in %#v", tt.diff, tt.want)
			}
		})
	}
}

func TestReadFileDiffOfARenameUnderItsOwnName(t *testing.T) {
	requireGitIntegration(t)
	// A quote in the name needs Git's header quoting; Windows cannot create it.
	name := "it\"em"
	if runtime.GOOS == "windows" {
		name = "item"
	}
	inside := name + "/child"
	tests := []struct {
		name, from, to string
	}{
		{name: "file into a directory of its name", from: name, to: inside},
		{name: "file out of a directory onto its name", from: inside, to: name},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			fixtureGit(t, dir, "init", "--quiet", "-b", "main")
			fixtureGit(t, dir, "config", "user.name", "Fixture")
			fixtureGit(t, dir, "config", "user.email", "fixture@example.test")
			// The patch must not follow the checkout's own diff settings.
			fixtureGit(t, dir, "config", "diff.noprefix", "true")
			fixtureGit(t, dir, "config", "diff.mnemonicPrefix", "true")
			write := func(path, content string) {
				t.Helper()
				full := filepath.Join(dir, filepath.FromSlash(path))
				if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(tt.from, "moved one\nmoved two\nmoved three\n")
			if tt.from == inside {
				write(name+"/other", "stays out of the patch\n")
			}
			fixtureGit(t, dir, "add", "--all")
			fixtureGit(t, dir, "commit", "--quiet", "-m", "before")
			if err := os.Rename(filepath.Join(dir, filepath.FromSlash(tt.from)), filepath.Join(dir, "moving")); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			if tt.to == inside {
				write(name+"/other", "stays out of the patch\n")
			}
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, filepath.FromSlash(tt.to))), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(dir, "moving"), filepath.Join(dir, filepath.FromSlash(tt.to))); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, dir, "add", "--all")
			w := New(dir)
			repo, err := w.ReadRepository(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(repo.Changes, func(change FileChange) bool { return change.From != "" })
			if at < 0 || repo.Changes[at].Path != tt.to || repo.Changes[at].From != tt.from {
				t.Fatalf("pending changes = %+v", repo.Changes)
			}
			pending, err := w.ReadFileDiff(t.Context(), "", repo.Changes[at])
			if err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, dir, "commit", "--quiet", "-m", "after")
			head, err := projectid.ObserveGit(t.Context(), dir, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			detail, err := w.ReadCommit(t.Context(), strings.TrimSpace(head))
			if err != nil {
				t.Fatal(err)
			}
			at = slices.IndexFunc(detail.Files, func(change FileChange) bool { return change.From != "" })
			if at < 0 || detail.Files[at].Path != tt.to || detail.Files[at].From != tt.from {
				t.Fatalf("committed files = %+v", detail.Files)
			}
			committed, err := w.ReadFileDiff(t.Context(), detail.Hash, detail.Files[at])
			if err != nil {
				t.Fatal(err)
			}
			want := "similarity index 100%\nrename from " + gitQuote(tt.from) + "\nrename to " + gitQuote(tt.to) + "\n"
			for state, diff := range map[string]string{"pending": pending, "committed": committed} {
				if strings.Count(diff, "diff --git ") != 1 || !strings.HasSuffix(diff, want) {
					t.Errorf("%s ReadFileDiff\n Recv: %#v\n Want one patch ending in %#v", state, diff, want)
				}
			}
		})
	}
}

func TestReadFileDiffOfACopyWhoseSourceChanged(t *testing.T) {
	requireGitIntegration(t)
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "--quiet", "-b", "main")
	fixtureGit(t, dir, "config", "user.name", "Fixture")
	fixtureGit(t, dir, "config", "user.email", "fixture@example.test")
	fixtureGit(t, dir, "config", "diff.renames", "copies")
	source := "one\ntwo\nthree\nfour\n"
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("source.txt", source)
	fixtureGit(t, dir, "add", "--all")
	fixtureGit(t, dir, "commit", "--quiet", "-m", "source")
	write("copy.txt", source)
	write("source.txt", source+"five\n")
	fixtureGit(t, dir, "add", "--all")
	fixtureGit(t, dir, "commit", "--quiet", "-m", "copy and edit")
	head, err := projectid.ObserveGit(t.Context(), dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	w := New(dir)
	detail, err := w.ReadCommit(t.Context(), strings.TrimSpace(head))
	wantFiles := []FileChange{{Status: "C", Path: "copy.txt", From: "source.txt"}, {Status: "M", Path: "source.txt"}}
	if err != nil || !reflect.DeepEqual(detail.Files, wantFiles) {
		t.Fatalf("committed files\n Recv: %#v, %v\n Want %#v", detail.Files, err, wantFiles)
	}
	tests := []struct {
		name   string
		change FileChange
		want   string
	}{
		{name: "copy", change: detail.Files[0], want: "similarity index 100%\ncopy from source.txt\ncopy to copy.txt\n"},
		{name: "edited source", change: detail.Files[1], want: " four\n+five\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diff, err := w.ReadFileDiff(t.Context(), detail.Hash, tt.change)
			if err != nil || strings.Count(diff, "diff --git ") != 1 || !strings.HasSuffix(diff, tt.want) {
				t.Errorf("ReadFileDiff(%+v)\n Recv: %#v, %v\n Want one patch ending in %#v", tt.change, diff, err, tt.want)
			}
		})
	}
}

func TestReadFileDiffOfAStagedRenameRewrittenAfterwards(t *testing.T) {
	requireGitIntegration(t)
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "--quiet", "-b", "main")
	fixtureGit(t, dir, "config", "user.name", "Fixture")
	fixtureGit(t, dir, "config", "user.email", "fixture@example.test")
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("old", "one\ntwo\nthree\nfour\n")
	write("other", "unrelated\n")
	fixtureGit(t, dir, "add", "--all")
	fixtureGit(t, dir, "commit", "--quiet", "-m", "before")
	fixtureGit(t, dir, "mv", "old", "new")
	write("new", "entirely\ndifferent\ntext\n")
	write("other", "unrelated edit\n")
	w := New(dir)
	repo, err := w.ReadRepository(t.Context())
	wantChanges := []FileChange{{Status: "RM", Path: "new", From: "old"}, {Status: "M", Path: "other"}}
	if err != nil || !reflect.DeepEqual(repo.Changes, wantChanges) {
		t.Fatalf("pending changes\n Recv: %#v, %v\n Want %#v", repo.Changes, err, wantChanges)
	}
	diff, err := w.ReadFileDiff(t.Context(), "", repo.Changes[0])
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, want string
		count      int
	}{
		{name: "two patches", want: "diff --git ", count: 2},
		{name: "new file added", want: "+++ b/new\n@@ -0,0 +1,3 @@\n+entirely\n+different\n+text\n", count: 1},
		{name: "old file removed", want: "--- a/old\n+++ /dev/null\n@@ -1,4 +0,0 @@\n-one\n", count: 1},
		{name: "unrelated file left out", want: "other", count: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := strings.Count(diff, tt.want); got != tt.count {
				t.Errorf("ReadFileDiff count of %q\n Recv: %#v in %#v\n Want %#v", tt.want, got, diff, tt.count)
			}
		})
	}
}

func TestGitQuoteAndFilePatch(t *testing.T) {
	patches := "diff --git a/item/other b/item/other\nnew file mode 100644\n@@ -0,0 +1 @@\n+diff --git a/item b/item/child\n" +
		"diff --git \"a/it\\\"em\" \"b/it\\\"em/child\"\nrename from \"it\\\"em\"\ndiff --git a/item b/item/child\nrename from item\n"
	tests := []struct {
		name, from, to, wantQuoted, want string
	}{
		{name: "plain names", from: "item", to: "item/child", wantQuoted: "item", want: "diff --git a/item b/item/child\nrename from item\n"},
		{name: "quote in the name", from: "it\"em", to: "it\"em/child", wantQuoted: "\"it\\\"em\"", want: "diff --git \"a/it\\\"em\" \"b/it\\\"em/child\"\nrename from \"it\\\"em\"\n"},
		{name: "space and non-ASCII stay unquoted", from: "a café", to: "a café/x", wantQuoted: "a café"},
		{name: "control characters", from: "a\tb\x01\\", to: "a\tb\x01\\/x", wantQuoted: "\"a\\tb\\001\\\\\""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := gitQuote(tt.from); got != tt.wantQuoted {
				t.Errorf("gitQuote(%q)\n Recv: %#v\n Want %#v", tt.from, got, tt.wantQuoted)
			}
			if got := filePatch(patches, tt.from, tt.to); got != tt.want {
				t.Errorf("filePatch(%q, %q)\n Recv: %#v\n Want %#v", tt.from, tt.to, got, tt.want)
			}
		})
	}
}

func TestUntrackedDiff(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, path string
		content    []byte
		want       string
		wantErr    bool
	}{
		{name: "text", path: "notes.txt", content: []byte("one\ntwo\n"), want: "new file\n--- /dev/null\n+++ b/notes.txt\n@@ -0,0 +1,2 @@\n+one\n+two\n"},
		{name: "no trailing newline", path: "tail.txt", content: []byte("one"), want: "new file\n--- /dev/null\n+++ b/tail.txt\n@@ -0,0 +1,1 @@\n+one\n\\ No newline at end of file\n"},
		{name: "name with a quote and a tab", path: "odd\t\"name\".txt", content: []byte("one\n"), want: "new file\n--- /dev/null\n+++ \"b/odd\\t\\\"name\\\".txt\"\n@@ -0,0 +1,1 @@\n+one\n"},
		{name: "empty", path: "empty.txt", content: []byte{}, want: "new file\n--- /dev/null\n+++ b/empty.txt\n"},
		{name: "binary", path: "image.bin", content: []byte{1, 0, 2}, want: "new file\n--- /dev/null\n+++ b/image.bin\nBinary file\n"},
		{name: "directory", path: "folder/", wantErr: true},
		{name: "missing", path: "gone.txt", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.ContainsAny(tt.path, "\t\"") {
				t.Skip("Windows file names cannot hold a tab or a quote")
			}
			if tt.content != nil {
				if err := os.WriteFile(filepath.Join(dir, tt.path), tt.content, 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := untrackedDiff(dir, tt.path)
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("untrackedDiff(%q)\n Recv: %#v, %v\n Want %#v, error %v", tt.path, got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestReadRepositoryHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(t.TempDir()).ReadRepository(ctx); err == nil {
		t.Fatal("cancelled repository read succeeded")
	}
}

func TestReadRepositoryForUnbornCheckout(t *testing.T) {
	requireGitIntegration(t)
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "--quiet", "-b", "initial")
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, dir, "add", "README.md")
	staged := FileChange{Status: "A", Path: "README.md"}
	if diff, err := New(dir).ReadFileDiff(context.Background(), "", staged); err != nil || !strings.HasSuffix(diff, "@@ -0,0 +1 @@\n+hello\n") {
		t.Errorf("ReadFileDiff before the first commit\n Recv: %#v, %v\n Want %#v", diff, err, "+hello")
	}
	fixtureGit(t, dir, "rm", "--quiet", "--cached", "README.md")
	if err := os.Remove(filepath.Join(dir, "README.md")); err != nil {
		t.Fatal(err)
	}
	got, err := New(dir).ReadRepository(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != "" || got.Default != "" || len(got.Branches) != 0 || len(got.Changes) != 1 {
		t.Fatalf("unborn checkout repository = %+v", got)
	}
}

func TestReadRepositoryDisablesConfiguredFSMonitor(t *testing.T) {
	requireGitIntegration(t)
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a local shell hook")
	}
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "--quiet", "-b", "main")
	marker := filepath.Join(t.TempDir(), "fsmonitor-ran")
	hook := filepath.Join(t.TempDir(), "fsmonitor")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch \""+marker+"\"\necho token\n"), 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, dir, "config", "core.fsmonitor", hook)
	if _, err := New(dir).ReadRepository(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("configured fsmonitor executed during repository read: stat err=%v", err)
	}
}

func fixtureGit(t *testing.T, directory string, args ...string) {
	t.Helper()
	if _, err := projectid.ObserveGit(t.Context(), directory, args...); err != nil {
		t.Fatalf("fixture git: %v", err)
	}
}

func requireGitIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("set AMUX_INTEGRATION=1 to exercise real Git")
	}
}
