package tools

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func importGitCommand(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func importGitFixture(t *testing.T) (KnowledgeSource, string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "missing"))
	source := importSourceFixture(t)
	repo := t.TempDir()
	importGitCommand(t, repo, "init", "-q")
	importGitCommand(t, repo, "config", "user.name", "Fixture")
	importGitCommand(t, repo, "config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(repo, "existing.txt"), []byte("preserve\n"), 0600); err != nil {
		t.Fatal(err)
	}
	importGitCommand(t, repo, "add", "existing.txt")
	importGitCommand(t, repo, "commit", "-qm", "initial")
	return source, repo
}

func importSourceFixture(t *testing.T) KnowledgeSource {
	t.Helper()
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE resource_versions SET indexed_at=id`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO resources(id,project_id,namespace,origin_kind,authority,canonical_uri,origin_id) VALUES(3,'project','symbol','local-derived','derived','symbol:derived','derived'),(4,'project','okf','local-derived','derived','okf:observation','okf-synth'),(5,'project','external','external','derived','https://reference.invalid/opaque','external'),(6,'other','okf','repository','repository','okf:foreign','fixture'); UPDATE edges SET dst_resource_id=5 WHERE id=41`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := ReadKnowledgeSource(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

type fixtureImportRepository struct {
	committed   []map[string]string
	staged      string
	index       map[string]string
	ignored     string
	afterCommit func(checkout string) error
}

func (repo *fixtureImportRepository) checkoutTools() CheckoutTools {
	head := repo.committed[len(repo.committed)-1]
	index := repo.index
	if index == nil {
		index = head
	}
	return CheckoutTools{Git: &checkoutFixtureGit{staged: index, head: head}}
}

func (repo *fixtureImportRepository) stageFiles(t *testing.T, checkout string, paths ...string) {
	t.Helper()
	if repo.index == nil {
		repo.index = maps.Clone(repo.committed[len(repo.committed)-1])
	}
	for _, path := range paths {
		contents, err := os.ReadFile(filepath.Join(checkout, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		repo.index[path] = string(contents)
	}
}

func (repo *fixtureImportRepository) commitStaged() {
	repo.committed = append(repo.committed, repo.index)
	repo.index = nil
}

func importFixtureFiles(checkout string) (map[string]string, error) {
	files := make(map[string]string)
	err := fs.WalkDir(os.DirFS(checkout), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(filepath.Join(checkout, filepath.FromSlash(path)))
		if err != nil {
			return err
		}
		files[path] = string(content)
		return nil
	})
	return files, err
}

func (repo *fixtureImportRepository) run(ctx context.Context, checkout string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch {
	case slices.Equal(args, []string{"rev-parse", "--show-toplevel"}):
		return []byte(checkout + "\n"), nil
	case slices.Equal(args, []string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}):
		files, err := importFixtureFiles(checkout)
		if err != nil {
			return nil, err
		}
		head := repo.committed[len(repo.committed)-1]
		var status strings.Builder
		for path, body := range files {
			switch prior, tracked := head[path]; {
			case !tracked:
				status.WriteString("?? " + path + "\x00")
			case body != prior:
				status.WriteString(" M " + path + "\x00")
			}
		}
		for path := range head {
			if _, present := files[path]; !present {
				status.WriteString(" D " + path + "\x00")
			}
		}
		return []byte(status.String()), nil
	case len(args) == 3 && slices.Equal(args[:2], []string{"add", "--"}):
		repo.staged = args[2]
		return nil, nil
	case len(args) == 6 && slices.Equal(args[:5], []string{"commit", "--quiet", "-m", "Import knowledge snapshot", "--"}):
		if repo.staged != args[5] {
			return nil, fmt.Errorf("commit destination %q differs from staged path %q", args[5], repo.staged)
		}
		files, err := importFixtureFiles(checkout)
		if err != nil {
			return nil, err
		}
		previous := repo.committed[len(repo.committed)-1]
		if maps.Equal(previous, files) {
			return nil, fmt.Errorf("commit has no changes")
		}
		repo.committed = append(repo.committed, files)
		repo.staged = ""
		repo.index = nil
		if repo.afterCommit != nil {
			return nil, repo.afterCommit(checkout)
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("unexpected Git import operation %q", args)
	}
}

func (repo *fixtureImportRepository) checkDestination(ctx context.Context, checkout, manifest string) error {
	return repo.checkPaths(ctx, checkout, []string{manifest})
}

func (repo *fixtureImportRepository) checkPaths(ctx context.Context, _ string, paths []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, path := range paths {
		if repo.ignored != "" && strings.HasPrefix(filepath.ToSlash(path), repo.ignored+"/") {
			return fmt.Errorf("ignored import fixture path %s", path)
		}
	}
	return nil
}

func newFixtureImportCheckout(t *testing.T) (string, *fixtureImportRepository) {
	t.Helper()
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "existing.txt"), []byte("preserve\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := importFixtureFiles(repo)
	if err != nil {
		t.Fatal(err)
	}
	return repo, &fixtureImportRepository{committed: []map[string]string{snapshot}}
}

func requireKnowledgeGitIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("requires the native Git import adapter")
	}
}

func TestKnowledgeImportRepositoryOperations(t *testing.T) {
	const directory = "knowledge[1]/import"
	options := KnowledgeGitImport{SourceNamespace: "fixture", SourceProject: "project", DestinationProject: "mapped-project", Directory: directory}
	tests := []struct {
		name     string
		setup    func(*testing.T, string, *fixtureImportRepository)
		wantErr  string
		wantBody string
	}{
		{name: "literal path and raw body", wantBody: "body"},
		{name: "dirty checkout", setup: func(t *testing.T, root string, _ *fixtureImportRepository) {
			writeFixture(t, root, "unrelated.txt", "user change")
		}, wantErr: "checkout is not clean"},
		{name: "ignored destination", setup: func(_ *testing.T, _ string, repo *fixtureImportRepository) {
			repo.ignored = "knowledge[1]"
		}, wantErr: "ignored import fixture path"},
		{name: "post commit mutation", setup: func(_ *testing.T, _ string, repo *fixtureImportRepository) {
			repo.afterCommit = func(root string) error {
				if len(repo.committed) != 6 {
					return nil
				}
				return os.WriteFile(filepath.Join(root, directory, "resources/1/body.md"), []byte("changed by hook\n"), 0600)
			}
		}, wantErr: "commit changed its files", wantBody: "changed by hook\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := importSourceFixture(t)
			root, repo := newFixtureImportCheckout(t)
			selection := options
			selection.Checkout = root
			if tt.setup != nil {
				tt.setup(t, root, repo)
			}
			err := importKnowledgeGit(t.Context(), source, selection, repo)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("import error\n Recv: %v\n Want: error containing %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tt.wantBody == "" {
				if _, err := os.Stat(filepath.Join(root, directory)); !os.IsNotExist(err) {
					t.Errorf("rejected import wrote destination: %v", err)
				}
				return
			}
			got, err := os.ReadFile(filepath.Join(root, directory, "resources/1/body.md"))
			if err != nil || string(got) != tt.wantBody {
				t.Errorf("import body\n Recv: %q, %v\n Want: %q, nil", got, err, tt.wantBody)
			}
			if tt.wantErr != "" {
				return
			}
			if got := len(repo.committed); got != 6 {
				t.Fatalf("commit count = %d, want 6", got)
			}
			if err := importKnowledgeGit(t.Context(), source, selection, repo); err != nil || len(repo.committed) != 6 {
				t.Fatalf("completed replay left %d commits with error %v", len(repo.committed), err)
			}
			start := repo.committed[2]
			resumeRoot := t.TempDir()
			for path, body := range start {
				writeFixture(t, resumeRoot, path, body)
			}
			selection.Checkout = resumeRoot
			resume := &fixtureImportRepository{committed: []map[string]string{start}}
			if err := importKnowledgeGit(t.Context(), source, selection, resume); err != nil {
				t.Fatalf("resume import: %v", err)
			}
			if got := resume.committed[len(resume.committed)-1]; !maps.Equal(got, repo.committed[5]) {
				t.Error("resumed import and completed import differ")
			}
		})
	}
}

func TestKnowledgeGitReplayAndResume(t *testing.T) {
	requireKnowledgeGitIntegration(t)
	source, repo := importGitFixture(t)
	options := KnowledgeGitImport{SourceNamespace: "agent-tools-fixture", SourceProject: "project", DestinationProject: "mapped-project", Checkout: repo, Directory: "knowledge/imported"}
	if err := ImportKnowledgeGit(t.Context(), source, options); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(repo, "knowledge/imported/resources/1/body.md")); err != nil || string(data) != "body" {
		t.Fatalf("body=%q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "knowledge/imported/resources/2/body.md")); !os.IsNotExist(err) {
		t.Fatalf("null current version has body: %v", err)
	}
	for _, id := range []string{"3", "4", "5", "6"} {
		if _, err := os.Stat(filepath.Join(repo, "knowledge/imported/resources", id)); !os.IsNotExist(err) {
			t.Fatalf("excluded resource %s imported: %v", id, err)
		}
	}
	metadata, err := os.ReadFile(filepath.Join(repo, "knowledge/imported/resources/1/current.json"))
	if err != nil || !strings.Contains(string(metadata), "https://reference.invalid/opaque") {
		t.Fatalf("opaque edge reference missing: %s %v", metadata, err)
	}
	manifest, err := os.ReadFile(filepath.Join(repo, "knowledge/imported/manifest.json"))
	if err != nil || !strings.Contains(string(manifest), `"derived_code": 1`) || !strings.Contains(string(manifest), `"local_derived": 1`) || !strings.Contains(string(manifest), `"external_reference": 1`) {
		t.Fatalf("excluded counts missing: %s %v", manifest, err)
	}
	if data, err := os.ReadFile(filepath.Join(repo, "existing.txt")); err != nil || string(data) != "preserve\n" {
		t.Fatalf("unrelated file changed: %q %v", data, err)
	}
	commits := strings.Split(importGitCommand(t, repo, "rev-list", "--reverse", "HEAD"), "\n")
	if len(commits) != 6 {
		t.Fatalf("got %d commits: %v", len(commits), commits)
	}
	before := importGitCommand(t, repo, "rev-parse", "HEAD")
	if err := ImportKnowledgeGit(t.Context(), source, options); err != nil {
		t.Fatal(err)
	}
	if after := importGitCommand(t, repo, "rev-parse", "HEAD"); after != before {
		t.Fatal("completed rerun made another commit")
	}
	clone := filepath.Join(t.TempDir(), "clone")
	cmd := exec.Command("git", "clone", "-q", repo, clone)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	importGitCommand(t, clone, "config", "user.name", "Fixture")
	importGitCommand(t, clone, "config", "user.email", "fixture@example.invalid")
	importGitCommand(t, clone, "switch", "-q", "-c", "resume", commits[2])
	options.Checkout = clone
	if err := ImportKnowledgeGit(t.Context(), source, options); err != nil {
		t.Fatalf("resume: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(clone, "knowledge/imported/resources/1/body.md"))
	if err != nil || string(data) != "body" {
		t.Fatalf("resumed body=%q %v", data, err)
	}
	if status := importGitCommand(t, clone, "status", "--porcelain"); status != "" {
		t.Fatalf("dirty after resume: %q", status)
	}
	owned := filepath.Join(repo, "knowledge/imported/resources/1/body.md")
	if err := os.WriteFile(owned, []byte("user-maintained change"), 0600); err != nil {
		t.Fatal(err)
	}
	importGitCommand(t, repo, "add", "knowledge/imported/resources/1/body.md")
	importGitCommand(t, repo, "commit", "-qm", "edit imported knowledge")
	options.Checkout = repo
	if err := ImportKnowledgeGit(t.Context(), source, options); err == nil {
		t.Fatal("accepted changed completed import")
	}
	if data, err := os.ReadFile(owned); err != nil || string(data) != "user-maintained change" {
		t.Fatalf("changed imported file overwritten: %q %v", data, err)
	}
}

func TestKnowledgeGitRejectsDirtyIgnoredAndConflictingDestination(t *testing.T) {
	source := importSourceFixture(t)
	repo, git := newFixtureImportCheckout(t)
	options := KnowledgeGitImport{SourceNamespace: "fixture", SourceProject: "project", DestinationProject: "target", Checkout: repo, Directory: "knowledge"}
	if err := os.WriteFile(filepath.Join(repo, "dirty"), []byte("user work"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := importKnowledgeGit(context.Background(), source, options, git); err == nil {
		t.Fatal("accepted dirty checkout")
	}
	if data, err := os.ReadFile(filepath.Join(repo, "dirty")); err != nil || string(data) != "user work" {
		t.Fatalf("user file changed: %q %v", data, err)
	}
	if err := os.Remove(filepath.Join(repo, "dirty")); err != nil {
		t.Fatal(err)
	}
	git.ignored = "knowledge"
	if err := importKnowledgeGit(context.Background(), source, options, git); err == nil {
		t.Fatal("accepted ignored destination")
	}
	if _, err := os.Stat(filepath.Join(repo, "knowledge")); !os.IsNotExist(err) {
		t.Fatalf("ignored destination was written: %v", err)
	}
	options.Directory = "../escape"
	if err := importKnowledgeGit(context.Background(), source, options, git); err == nil {
		t.Fatal("accepted escaping destination")
	}
	options.Directory = "safe"
	options.SourceProject = "__global__"
	if err := importKnowledgeGit(context.Background(), source, options, git); err == nil {
		t.Fatal("accepted global source")
	}
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE resources SET namespace='unknown' WHERE id=1; UPDATE resource_versions SET indexed_at=id`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	unknown, err := ReadKnowledgeSource(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	options.SourceProject = "project"
	if err = importKnowledgeGit(t.Context(), unknown, options, git); err == nil || !strings.Contains(err.Error(), "unsupported knowledge") {
		t.Fatalf("unknown namespace: %v", err)
	}
	if _, err = os.Stat(filepath.Join(repo, "safe")); !os.IsNotExist(err) {
		t.Fatalf("unsupported source changed checkout: %v", err)
	}
	options.SourceProject = "project"
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "unrelated"))
	if err := importKnowledgeGit(t.Context(), source, options, git); err == nil || !strings.Contains(err.Error(), "GIT_DIR") {
		t.Fatalf("accepted redirected Git environment: %v", err)
	}
}

func TestKnowledgeGitRejectsPostCommitHookMutation(t *testing.T) {
	requireKnowledgeGitIntegration(t)
	source, repo := importGitFixture(t)
	hooks := filepath.Join(t.TempDir(), "hooks")
	if err := os.MkdirAll(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	hook := "#!/bin/sh\nif grep -q '\"complete\": true' knowledge/imported/manifest.json; then\n  printf 'hook mutation\\n' > knowledge/imported/resources/1/body.md\nfi\n"
	if err := os.WriteFile(filepath.Join(hooks, "post-commit"), []byte(hook), 0700); err != nil {
		t.Fatal(err)
	}
	importGitCommand(t, repo, "config", "core.hooksPath", hooks)
	options := KnowledgeGitImport{SourceNamespace: "agent-tools-fixture", SourceProject: "project", DestinationProject: "mapped-project", Checkout: repo, Directory: "knowledge/imported"}
	if err := ImportKnowledgeGit(t.Context(), source, options); err == nil {
		t.Fatal("reported success after a post-commit hook changed imported content")
	}
	data, err := os.ReadFile(filepath.Join(repo, "knowledge/imported/resources/1/body.md"))
	if err != nil || string(data) != "hook mutation\n" {
		t.Fatalf("hook mutation was not retained for reconciliation: %q %v", data, err)
	}
}

func TestKnowledgeGitPreservesEmptyBlobBody(t *testing.T) {
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE resource_versions SET body=x'',indexed_at=id WHERE id=11; UPDATE resource_versions SET indexed_at=id WHERE id=12`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := ReadKnowledgeSource(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	versionTable := source.Tables["resource_versions"]
	bodyColumn := knowledgeColumn(versionTable, "body")
	if bodyColumn < 0 || len(versionTable.Rows) == 0 {
		t.Fatalf("source body column missing: %+v", versionTable.Columns)
	}
	if _, ok := versionTable.Rows[0][bodyColumn].([]byte); !ok {
		t.Fatalf("empty SQLite BLOB was not preserved as a BLOB: %#v", versionTable.Rows[0][bodyColumn])
	}
	repo, git := newFixtureImportCheckout(t)
	options := KnowledgeGitImport{SourceNamespace: "agent-tools-fixture", SourceProject: "project", DestinationProject: "mapped-project", Checkout: repo, Directory: "knowledge/empty-blob"}
	if err := importKnowledgeGit(t.Context(), source, options, git); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(repo, options.Directory, "resources/1/body.md"))
	if err != nil || len(body) != 0 {
		t.Fatalf("empty BLOB body=%q %v", body, err)
	}
}

func TestKnowledgeGitUsesLiteralDestinationPathspec(t *testing.T) {
	requireKnowledgeGitIntegration(t)
	source, repo := importGitFixture(t)
	options := KnowledgeGitImport{SourceNamespace: "agent-tools-fixture", SourceProject: "project", DestinationProject: "mapped-project", Checkout: repo, Directory: "knowledge[1]"}
	if err := ImportKnowledgeGit(t.Context(), source, options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, options.Directory, "manifest.json")); err != nil {
		t.Fatalf("literal import destination missing: %v", err)
	}
	if status := importGitCommand(t, repo, "status", "--porcelain=v1"); status != "" {
		t.Fatalf("literal import destination left checkout dirty: %q", status)
	}
}

func TestKnowledgeGitPreservesRawBodiesAcrossAutocrlfClone(t *testing.T) {
	requireKnowledgeGitIntegration(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "missing"))
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	const expected = "first line\nsecond line\r\nthird line\n"
	if _, err := db.Exec(`UPDATE resource_versions SET body=?,indexed_at=id`, expected); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := ReadKnowledgeSource(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	importGitCommand(t, repo, "init", "-q")
	importGitCommand(t, repo, "config", "user.name", "Fixture")
	importGitCommand(t, repo, "config", "user.email", "fixture@example.invalid")
	importGitCommand(t, repo, "config", "core.autocrlf", "true")
	if err := os.WriteFile(filepath.Join(repo, "existing.txt"), []byte("preserve\n"), 0600); err != nil {
		t.Fatal(err)
	}
	importGitCommand(t, repo, "add", "existing.txt")
	importGitCommand(t, repo, "commit", "-qm", "initial")
	options := KnowledgeGitImport{SourceNamespace: "agent-tools-fixture", SourceProject: "project", DestinationProject: "mapped-project", Checkout: repo, Directory: "knowledge/imported"}
	if err := ImportKnowledgeGit(t.Context(), source, options); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	command := exec.Command("git", "-c", "core.autocrlf=true", "clone", "-q", repo, clone)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("autocrlf clone: %v: %s", err, output)
	}
	importGitCommand(t, clone, "config", "user.name", "Fixture")
	importGitCommand(t, clone, "config", "user.email", "fixture@example.invalid")
	importGitCommand(t, clone, "config", "core.autocrlf", "true")
	options.Checkout = clone
	if err := ImportKnowledgeGit(t.Context(), source, options); err != nil {
		t.Fatalf("resume from autocrlf clone: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(clone, options.Directory, "resources/1/body.md"))
	if err != nil || string(body) != expected {
		t.Fatalf("cloned raw body=%q, want %q: %v", body, expected, err)
	}
}

func TestKnowledgeGitPreservesObservationsAndExcludesSynthesis(t *testing.T) {
	repo, git := newFixtureImportCheckout(t)
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
UPDATE resources SET external_id=CASE id WHEN 1 THEN 'base' ELSE 'actor' END,title=CASE id WHEN 1 THEN 'Base' ELSE 'Actor' END,kind='Thing';
UPDATE resource_versions SET indexed_at=id;
UPDATE edges SET relation='uses',confidence='high';
INSERT INTO resources(id,project_id,namespace,external_id,canonical_uri,kind,title,origin_kind,origin_id,authority,status,current_version_id,metadata_json) VALUES
(3,'project','okf','observations/unit.md','okf://project/okf-observe/observations/unit.md','Observation','Observed task','local-derived','okf-observe','derived','draft',14,'{"extractor":"okf-observe/1","work_id":"unit"}'),
(4,'project','okf','code/file.md','okf://project/okf-synth/code/file.md','CodeFile','Synthetic','local-derived','okf-synth','derived','stable',NULL,'{}'),
(5,'project','symbol','key','symbol://project/path#key','symbol/function','Excluded symbol','local-derived','repo://project/path','derived','stable',NULL,'{}');
INSERT INTO resource_versions(id,resource_id,revision,source_format,body,raw_metadata,content_hash,indexed_at) VALUES
(13,3,'old','okf/0.2','original observation','extractor: okf-observe/1','old-hash',13),
(14,3,'new','okf/0.2','durable observation','extractor: okf-observe/1','new-hash',14);
INSERT INTO edges(id,src_resource_id,dst_resource_id,relation,confidence,extractor,source_resource_id,source_version_id,content_hash,metadata_json) VALUES(43,3,5,'observed','high','okf/0.2',3,14,'edge-hash','{}');`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := ReadKnowledgeSource(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	opts := KnowledgeGitImport{SourceNamespace: "legacy", SourceProject: "project", DestinationProject: "target", Checkout: repo, Directory: "knowledge/observations"}
	if err := importKnowledgeGit(t.Context(), source, opts, git); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"4", "5"} {
		if _, err := os.Stat(filepath.Join(repo, opts.Directory, "resources", id)); !os.IsNotExist(err) {
			t.Fatalf("derived resource %s retained: %v", id, err)
		}
	}
	catalog, err := LoadImportedKnowledge(t.Context(), repo, opts.Directory, "target")
	if err != nil {
		t.Fatal(err)
	}
	item, err := catalog.Resolve("okf://project/okf-observe/observations/unit.md")
	if err != nil || item == nil || string(item.Body) != "durable observation" || !strings.Contains(string(item.Metadata), "okf-observe/1") {
		t.Fatalf("observation=%+v err=%v", item, err)
	}
	graph, err := catalog.Graph(t.Context(), item.URI, GraphOptions{Direction: "out", Depth: 1, Limit: 10})
	if err != nil || !strings.Contains(graph, "?symbol://project/path#key") {
		t.Fatalf("observation graph=%q err=%v", graph, err)
	}
	bodyPath := opts.Directory + "/resources/3/body.md"
	var versions []string
	for _, commit := range git.committed {
		if body, present := commit[bodyPath]; present && (len(versions) == 0 || body != versions[len(versions)-1]) {
			versions = append(versions, body)
		}
	}
	if want := []string{"original observation", "durable observation"}; !slices.Equal(versions, want) {
		t.Fatalf("observation versions\n Recv: %q\n Want: %q", versions, want)
	}
	unknownPath := knowledgeSourceFixture(t, 2, false)
	unknownDB, err := sql.Open("sqlite", unknownPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = unknownDB.Exec(`UPDATE resources SET namespace='okf',origin_kind='local-derived',authority='derived',origin_id='unrecognized-producer' WHERE id=1; UPDATE resource_versions SET indexed_at=id`); err != nil {
		t.Fatal(err)
	}
	if err = unknownDB.Close(); err != nil {
		t.Fatal(err)
	}
	unknown, err := ReadKnowledgeSource(t.Context(), unknownPath)
	if err != nil {
		t.Fatal(err)
	}
	opts.Directory = "knowledge/unknown"
	if err = importKnowledgeGit(t.Context(), unknown, opts, git); err == nil || !strings.Contains(err.Error(), "unrecognized-producer") {
		t.Fatalf("unknown origin: %v", err)
	}
	if _, err = os.Stat(filepath.Join(repo, opts.Directory)); !os.IsNotExist(err) {
		t.Fatalf("unknown origin wrote files: %v", err)
	}
}
