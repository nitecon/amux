package submission

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fixture struct{ root, remote string }

func newFixture(t *testing.T) fixture {
	t.Helper()
	requireIntegration(t)
	base := t.TempDir()
	f := fixture{root: filepath.Join(base, "work"), remote: filepath.Join(base, "remote.git")}
	if err := os.Mkdir(f.root, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.remote, 0755); err != nil {
		t.Fatal(err)
	}
	f.git(t, f.remote, "init", "--bare", "--initial-branch=main")
	f.git(t, f.root, "init", "--initial-branch=main")
	f.git(t, f.root, "config", "user.name", "Configured Author")
	f.git(t, f.root, "config", "user.email", "configured@example.invalid")
	f.git(t, f.root, "config", "commit.gpgsign", "false")
	write(t, filepath.Join(f.root, "base.txt"), "base\n")
	f.git(t, f.root, "add", "base.txt")
	f.git(t, f.root, "commit", "-m", "initial")
	f.git(t, f.root, "remote", "add", "origin", f.remote)
	f.git(t, f.root, "push", "-u", "origin", "main")
	return f
}

func requireIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("set AMUX_INTEGRATION=1 to exercise real Git and process fixtures")
	}
}

func (f fixture) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	c.Env = os.Environ()
	b, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}
func (f fixture) head(t *testing.T) string { return f.git(t, f.root, "rev-parse", "HEAD") }
func (f fixture) remoteHead(t *testing.T) string {
	return f.git(t, f.remote, "rev-parse", "refs/heads/main")
}
func write(t *testing.T, p, s string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(s), 0644); e != nil {
		t.Fatal(e)
	}
}
func taskID() string { return "01a1ea33-8180-7ce1-b5d1-e4b263a0454c" }

func TestSubmitAlreadyStagedDeletionWithExactPaths(t *testing.T) {
	for _, mode := range []Mode{CommitAndPush, PullRequestMode} {
		t.Run(string(mode), func(t *testing.T) {
			f := newFixture(t)
			f.git(t, f.root, "rm", "base.txt")
			write(t, filepath.Join(f.root, "chosen.txt"), "chosen\n")
			write(t, filepath.Join(f.root, "unrelated.txt"), "staged draft\n")
			f.git(t, f.root, "add", "unrelated.txt")
			write(t, filepath.Join(f.root, "unrelated.txt"), "unstaged draft\n")
			before := f.git(t, f.root, "diff", "--cached", "--binary")
			prefs := DefaultPreferences()
			prefs.Mode = mode
			out, err := Submit(context.Background(), Request{Root: f.root, TaskID: taskID(), Message: "Delete and add", Paths: []string{"base.txt", "chosen.txt"}}, prefs, func(context.Context, PullRequest) (string, error) { return "pull", nil })
			if err != nil {
				t.Fatal(err)
			}
			commit := out.Reference
			if mode == PullRequestMode {
				commit = "refs/heads/" + branchName(prefs.BranchPrefix, taskID())
				if got := f.git(t, f.root, "diff", "--cached", "--binary"); got != before {
					t.Fatal("PR submission changed the index")
				}
			}
			if got := f.git(t, f.remote, "diff-tree", "--no-commit-id", "--name-status", "-r", commit); got != "D\tbase.txt\nA\tchosen.txt" {
				t.Fatalf("unexpected submitted paths: %q", got)
			}
			if got := f.git(t, f.root, "show", ":unrelated.txt"); got != "staged draft" {
				t.Fatalf("unrelated index changed: %q", got)
			}
			if got, err := os.ReadFile(filepath.Join(f.root, "unrelated.txt")); err != nil || string(got) != "unstaged draft\n" {
				t.Fatalf("unrelated working file changed: %q, %v", got, err)
			}
		})
	}
}

func TestSubmitStagedDeletionOnlyAndRecreatedFile(t *testing.T) {
	for _, recreated := range []bool{false, true} {
		t.Run(fmt.Sprint(recreated), func(t *testing.T) {
			f := newFixture(t)
			f.git(t, f.root, "rm", "base.txt")
			if recreated {
				write(t, filepath.Join(f.root, "base.txt"), "replacement\n")
			}
			out, err := Submit(context.Background(), Request{Root: f.root, TaskID: taskID(), Message: "Update base", Paths: []string{"base.txt"}}, DefaultPreferences(), nil)
			if err != nil {
				t.Fatal(err)
			}
			want := "D\tbase.txt"
			if recreated {
				want = "M\tbase.txt"
				if got := f.git(t, f.remote, "show", out.Reference+":base.txt"); got != "replacement" {
					t.Fatalf("recreated file not submitted: %q", got)
				}
			}
			if got := f.git(t, f.remote, "diff-tree", "--no-commit-id", "--name-status", "-r", out.Reference); got != want {
				t.Fatalf("unexpected change: %q", got)
			}
		})
	}
}

func TestSubmitStagingFailureIncludesGitStderr(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.root, "chosen.txt"), "chosen\n")
	write(t, filepath.Join(f.root, ".git", "index.lock"), "locked\n")
	before := f.head(t)
	_, err := Submit(context.Background(), Request{Root: f.root, TaskID: taskID(), Message: "Try staging", Paths: []string{"chosen.txt"}}, DefaultPreferences(), nil)
	if err == nil || !strings.Contains(err.Error(), "git add failed (exit status 128)") || !strings.Contains(err.Error(), "index.lock") || !strings.Contains(err.Error(), "File exists") {
		t.Fatalf("missing staging diagnostics: %v", err)
	}
	if f.head(t) != before || f.remoteHead(t) != before {
		t.Fatal("staging failure committed or published work")
	}
}

func TestSubmitSanitizesGitEnvironmentAndPreservesConfiguredIdentityAndHooks(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.root, "chosen.txt"), "submitted\n")
	f.git(t, f.root, "add", "chosen.txt")
	hook := filepath.Join(t.TempDir(), "hooks")
	if e := os.Mkdir(hook, 0755); e != nil {
		t.Fatal(e)
	}
	marker := filepath.Join(t.TempDir(), "hook-ran")
	script := "#!/bin/sh\nprintf ran > " + fmt.Sprintf("%q", marker) + "\n"
	write(t, filepath.Join(hook, "pre-commit"), script)
	if e := os.Chmod(filepath.Join(hook, "pre-commit"), 0755); e != nil {
		t.Fatal(e)
	}
	f.git(t, f.root, "config", "core.hooksPath", hook)
	t.Setenv("GIT_AUTHOR_NAME", "Injected Author")
	t.Setenv("GIT_AUTHOR_EMAIL", "injected@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Injected Committer")
	t.Setenv("GIT_COMMITTER_EMAIL", "injected-committer@example.invalid")
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "poison-index"))
	t.Setenv("GIT_LITERAL_PATHSPECS", "0")
	out, e := Submit(context.Background(), Request{Root: f.root, TaskID: taskID(), Message: "Do work\n\nCo-Authored-By: fake <fake@example.invalid>\nAmuxID: wrong", Paths: []string{"chosen.txt"}}, DefaultPreferences(), nil)
	if e != nil {
		t.Fatal(e)
	}
	if out.Reference != f.remoteHead(t) {
		t.Fatalf("reference %s != remote head", out.Reference)
	}
	if got := f.git(t, f.root, "show", "-s", "--format=%an <%ae>%n%B", out.Reference); !strings.HasPrefix(got, "Configured Author <configured@example.invalid>\nDo work\n\nAmuxID: "+taskID()) {
		t.Fatalf("unexpected author/message: %q", got)
	}
	if got, _ := os.ReadFile(marker); string(got) != "ran" {
		t.Fatalf("configured hook did not run: %q", got)
	}
}

func TestHookStderrIsNotIncludedInSubmissionError(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.root, "chosen.txt"), "submitted\n")
	hookDir := filepath.Join(t.TempDir(), "hooks")
	if err := os.Mkdir(hookDir, 0755); err != nil {
		t.Fatal(err)
	}
	f.git(t, f.root, "config", "core.hooksPath", hookDir)
	const secret = "synthetic-hook-secret-DO-NOT-LEAK"
	write(t, filepath.Join(hookDir, "pre-commit"), "#!/bin/sh\necho '"+secret+"' >&2\nexit 1\n")
	if err := os.Chmod(filepath.Join(hookDir, "pre-commit"), 0755); err != nil {
		t.Fatal(err)
	}
	_, err := Submit(context.Background(), Request{Root: f.root, TaskID: taskID(), Message: "Try commit", Paths: []string{"chosen.txt"}}, DefaultPreferences(), nil)
	if err == nil {
		t.Fatal("failing hook unexpectedly succeeded")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("subprocess stderr leaked into error: %v", err)
	}
	if !strings.Contains(err.Error(), "git commit failed") {
		t.Fatalf("safe error lost command context: %v", err)
	}
}

func symlinkForTest(t *testing.T, target, link string) {
	t.Helper()
	// ERROR_PRIVILEGE_NOT_HELD is only defined by syscall on Windows.
	const errorPrivilegeNotHeld = syscall.Errno(1314)
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" && errors.Is(err, errorPrivilegeNotHeld) {
			t.Skipf("creating symlinks requires a Windows privilege: %v", err)
		}
		t.Fatal(err)
	}
}

func TestSubmitAllowsDeletedPathThroughSymlinkedParentAndRejectsIgnoredPath(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.root, "real", "deleted.txt"), "old\n")
	f.git(t, f.root, "add", "real/deleted.txt")
	f.git(t, f.root, "commit", "-m", "add deleted target")
	f.git(t, f.root, "push")
	symlinkForTest(t, filepath.Join(f.root, "real"), filepath.Join(f.root, "alias"))
	if e := os.Remove(filepath.Join(f.root, "real", "deleted.txt")); e != nil {
		t.Fatal(e)
	}
	out, e := Submit(context.Background(), Request{Root: f.root, TaskID: taskID(), Message: "Remove file", Paths: []string{"alias/deleted.txt", "real/deleted.txt"}}, DefaultPreferences(), nil)
	if e != nil {
		t.Fatal(e)
	}
	if len(out.Files) != 1 || out.Files[0] != "real/deleted.txt" {
		t.Fatalf("canonical/deduplicated files: %#v", out.Files)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	write(t, filepath.Join(outside, "escape.txt"), "outside edit\n")
	symlinkForTest(t, outside, filepath.Join(f.root, "escape"))
	if _, e = Submit(context.Background(), Request{Root: f.root, TaskID: taskID(), Message: "Escape", Paths: []string{"escape/escape.txt"}}, DefaultPreferences(), nil); e == nil || !strings.Contains(e.Error(), "not inside the project") {
		t.Fatalf("symlink escape should be rejected: %v", e)
	}
	f.git(t, f.root, "config", "core.excludesfile", filepath.Join(t.TempDir(), "ignore"))
	ignore := f.git(t, f.root, "config", "--get", "core.excludesfile")
	write(t, ignore, "ignored.txt\n")
	write(t, filepath.Join(f.root, "ignored.txt"), "ignored\n")
	_, e = Submit(context.Background(), Request{Root: f.root, TaskID: taskID(), Message: "Ignore", Paths: []string{"ignored.txt"}}, DefaultPreferences(), nil)
	if e == nil || !strings.Contains(e.Error(), "has no changes to submit") {
		t.Fatalf("ignored path should be rejected: %v", e)
	}
}

func TestSubmitHandlesLongNULPathspecListInInputOrder(t *testing.T) {
	f := newFixture(t)
	paths := make([]string, 0, 850)
	for i := 0; i < 850; i++ {
		name := fmt.Sprintf("dir/file-%04d.txt", i)
		write(t, filepath.Join(f.root, name), "content\n")
		paths = append(paths, name)
	}
	paths = append([]string{paths[17], "dir/file-0000.txt"}, paths[1:]...)
	out, e := Submit(context.Background(), Request{Root: f.root, TaskID: taskID(), Message: "Many files", Paths: paths}, DefaultPreferences(), nil)
	if e != nil {
		t.Fatal(e)
	}
	if len(out.Files) != 850 || out.Files[0] != "dir/file-0017.txt" || out.Files[1] != "dir/file-0000.txt" {
		t.Fatalf("unexpected path order/dedup: len=%d first=%v", len(out.Files), out.Files[:2])
	}
}

func TestPreflightAndMessageCleaning(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	tests := []struct {
		name, message, wantError string
		mode                     Mode
	}{
		{name: "unknown mode", message: "x", mode: Mode("unknown"), wantError: "unknown"},
		{name: "missing opener", message: "x", mode: PullRequestMode, wantError: "pull request opener is required"},
		{name: "NUL message", message: "bad\x00message", mode: CommitAndPush, wantError: "without NUL"},
		{name: "attribution only", message: "CO-AUTHORED-BY: a <b>", mode: CommitAndPush, wantError: "empty once attribution lines are removed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := Request{Root: root, TaskID: taskID(), Message: tt.message, Paths: []string{"a"}}
			got, err := Submit(t.Context(), request, Preferences{Mode: tt.mode}, nil)
			if got != nil || err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Errorf("Submit preflight\n Recv: %v, %v\n Want: nil and error containing %q", got, err, tt.wantError)
			}
		})
	}
	got := cleanMessage("\n Keep  \t\n\n\nGenerated with [Copilot]\nRefs: #4\n")
	if got != " Keep\n\nRefs: #4" {
		t.Fatalf("cleaned message = %q", got)
	}
	if _, e := uuid.Parse(taskID()); e != nil {
		t.Fatal(e)
	}
}

func TestSubmitRejectsEmptyRootBeforeGit(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := Submit(context.Background(), Request{
		Root: "", TaskID: taskID(), Message: "Task change", Paths: []string{"selected.txt"},
	}, DefaultPreferences(), nil)
	if err == nil || err.Error() != "project root must not be empty" {
		t.Fatalf("empty root was not rejected during preflight: %v", err)
	}
}

func TestPublishSubmissionWithExactRemoteLease(t *testing.T) {
	expected := strings.Repeat("a", 40)
	commit := strings.Repeat("b", 40)
	const ref = "refs/heads/amux/task"
	rejected := errors.New("remote advanced")
	tests := []struct {
		name, expected, wantLease string
		create, diverged          bool
		pushErr                   error
		wantError                 string
	}{
		{name: "create missing branch", create: true, wantLease: "--force-with-lease=" + ref + ":"},
		{name: "advance exact expected tip", expected: expected, wantLease: "--force-with-lease=" + ref + ":" + expected},
		{name: "reject divergent local commit", expected: expected, diverged: true, wantError: "does not contain the expected remote tip"},
		{name: "preserve rejected commit locally", expected: expected, wantLease: "--force-with-lease=" + ref + ":" + expected, pushErr: rejected, wantError: "kept locally and was not pushed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pushed := false
			r := &repo{runGit: func(_ context.Context, args ...string) ([]byte, error) {
				if slices.Equal(args, []string{"merge-base", "--is-ancestor", expected, commit}) && tt.expected != "" {
					if tt.diverged {
						return nil, errors.New("non-ancestor")
					}
					return nil, nil
				}
				if tt.wantLease != "" && slices.Equal(args, []string{"push", tt.wantLease, "--", "origin", commit + ":" + ref}) {
					pushed = true
					return nil, tt.pushErr
				}
				t.Fatalf("unexpected Git command: %q", args)
				return nil, nil
			}}
			got, err := r.publishSubmission(t.Context(), upstream{remote: "origin", merge: ref}, commit, taskID(), nil, true, tt.expected, tt.create)
			if tt.wantError != "" {
				if got != "" || err == nil || !strings.Contains(err.Error(), tt.wantError) || (tt.pushErr != nil && !errors.Is(err, tt.pushErr)) {
					t.Errorf("publishSubmission\n Recv: %q, %v\n Want: empty result, error containing %q", got, err, tt.wantError)
				}
			} else if got != commit || err != nil {
				t.Errorf("publishSubmission\n Recv: %q, %v\n Want: %q, nil", got, err, commit)
			}
			if pushed != (tt.wantLease != "") {
				t.Errorf("Git push attempted\n Recv: %t\n Want: %t", pushed, tt.wantLease != "")
			}
		})
	}
}

func TestSourceAttributionLinesAreRemovedAndBlankLinesCollapsed(t *testing.T) {
	message := "\nFix the parser\n\n\nHandles empty input.\n\nCo-Authored-By: Claude <noreply@anthropic.com>\nco-authored-by : x <y>\nAmuxID: 123\n🤖 Generated with [Claude Code](https://claude.com/claude-code)\nRefs: #4\n"
	if got, want := cleanMessage(message), "Fix the parser\n\nHandles empty input.\n\nRefs: #4"; got != want {
		t.Fatalf("cleanMessage() = %q, want %q", got, want)
	}
	if got := cleanMessage("Generated with care"); got != "Generated with care" {
		t.Fatalf("cleanMessage() removed ordinary text: %q", got)
	}
}

func TestSubmitWritesOnlyTheTaskAttribution(t *testing.T) {
	f := newFixture(t)
	request := Request{
		Root: f.root, TaskID: uuid.Nil.String(),
		Message: "Subject\nCo-authored-by: a <b>", Paths: []string{"base.txt"},
	}
	write(t, f.root+"/base.txt", "changed for nil UUID source contract\n")
	out, err := Submit(context.Background(), request, DefaultPreferences(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := f.git(t, f.root, "show", "-s", "--format=%B", out.Reference)
	want := "Subject\n\nAmuxID: " + uuid.Nil.String()
	if got != want {
		t.Fatalf("submitted commit message = %q, want %q", got, want)
	}

	request.Message = "CO-AUTHORED-BY: a <b>"
	if _, err := Submit(context.Background(), request, DefaultPreferences(), nil); err == nil || !strings.Contains(err.Error(), "empty once attribution lines are removed") {
		t.Fatalf("attribution-only submission error = %v", err)
	}
}

func TestSourcePreferencesDefaultToDirectPushAndUseFullUUIDBranchNames(t *testing.T) {
	preferences := DefaultPreferences()
	if preferences.Mode != CommitAndPush || preferences.BranchPrefix != "amux/" {
		t.Fatalf("default preferences = %+v", preferences)
	}
	first := "01a19a44-e705-743e-86f7-126db8e7b5eb"
	second := "01a19a44-e705-7c01-9a2b-3c4d5e6f7081"
	if got, want := branchName(" amux/ ", first), "amux/"+first; got != want {
		t.Fatalf("branchName() = %q, want %q", got, want)
	}
	if branchName("amux/", first) == branchName("amux/", second) {
		t.Fatal("UUIDv7 branch names collided after trimming to a shared timestamp prefix")
	}
}

const sourceTask = "018fd19a-7cb8-74a7-b629-85b9f5d132e7"

type sourceFixture struct {
	t            *testing.T
	root, remote string
}

func sourceGit(t *testing.T, directory string, args ...string) string {
	t.Helper()
	return strings.TrimSpace(sourceGitRaw(t, directory, args...))
}

func sourceGitRaw(t *testing.T, directory string, args ...string) string {
	t.Helper()
	output, err := sourceGitResult(directory, args...)
	if err != nil {
		t.Fatalf("synthetic git %v: %v\n%s", args, err, output)
	}
	return output
}

func sourceGitResult(directory string, args ...string) (string, error) {
	command := exec.Command("git", append([]string{"-C", directory}, args...)...)
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(variable), "GIT_") {
			command.Env = append(command.Env, variable)
		}
	}
	command.Env = append(command.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	output, err := command.CombinedOutput()
	return string(output), err
}

func newSourceFixture(t *testing.T) *sourceFixture {
	t.Helper()

	requireIntegration(t)
	base := t.TempDir()
	f := &sourceFixture{t: t, root: filepath.Join(base, "checkout"), remote: filepath.Join(base, "remote.git")}
	for _, directory := range []string{f.root, f.remote} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	sourceGit(t, f.remote, "init", "--bare", "--initial-branch=main", "--template=")
	sourceGit(t, f.root, "init", "--initial-branch=main", "--template=")
	configureSourceRepo(t, f.root, base)
	for _, file := range []string{"a.txt", "b.txt", "gone.txt"} {
		f.write(file, "base "+file+"\n")
	}
	sourceGit(t, f.root, "add", "--", ".")
	sourceGit(t, f.root, "commit", "-m", "Synthetic base")
	sourceGit(t, f.root, "remote", "add", "origin", f.remote)
	sourceGit(t, f.root, "push", "--set-upstream", "origin", "main")
	return f
}

func configureSourceRepo(t *testing.T, root, base string) {
	t.Helper()
	for key, value := range map[string]string{
		"user.name": "Synthetic Fixture", "user.email": "fixture@example.invalid",
		"commit.gpgSign": "false", "protocol.allow": "never", "protocol.file.allow": "always",
		"core.autocrlf": "false", "core.safecrlf": "false",
		"core.hooksPath": filepath.Join(base, "empty-hooks"),
	} {
		sourceGit(t, root, "config", "--local", key, value)
	}
}

func (f *sourceFixture) advance(name, body string) {
	f.t.Helper()
	peer := f.t.TempDir()
	sourceGit(f.t, peer, "init", "--initial-branch=main", "--template=")
	configureSourceRepo(f.t, peer, peer)
	sourceGit(f.t, peer, "remote", "add", "origin", f.remote)
	sourceGit(f.t, peer, "fetch", "origin")
	sourceGit(f.t, peer, "checkout", "-B", "main", "origin/main")
	path := filepath.Join(peer, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		f.t.Fatal(err)
	}
	sourceGit(f.t, peer, "add", "--", name)
	sourceGit(f.t, peer, "commit", "-m", "other "+name)
	sourceGit(f.t, peer, "push", "origin", "main")
}

func (f *sourceFixture) write(name, body string) {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sourceFixture) snapshot() []string {
	return []string{
		sourceGit(f.t, f.root, "rev-parse", "HEAD"),
		sourceGit(f.t, f.root, "symbolic-ref", "HEAD"),
		sourceGitRaw(f.t, f.root, "diff", "--binary"),
		sourceGitRaw(f.t, f.root, "diff", "--cached", "--binary"),
		sourceGitRaw(f.t, f.root, "status", "--porcelain=v1", "-z", "--untracked-files=all"),
	}
}

func assertSourceCommit(t *testing.T, root, commit string, files []string) {
	t.Helper()
	raw := sourceGitRaw(t, root, "diff-tree", "--no-commit-id", "--name-only", "--no-renames", "-r", "-z", commit)
	changed := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
	want := append([]string(nil), files...)
	sort.Strings(changed)
	sort.Strings(want)
	if !reflect.DeepEqual(changed, want) {
		t.Fatalf("committed paths=%q want=%q", changed, want)
	}
	message := sourceGit(t, root, "log", "-1", "--format=%B", commit)
	if strings.Count(message, "AmuxID: "+sourceTask) != 1 || strings.Contains(strings.ToLower(message), "co-authored-by") || strings.Contains(message, "Generated with") {
		t.Fatalf("submission message was not cleaned: %q", message)
	}
	if author := sourceGit(t, root, "log", "-1", "--format=%an <%ae>", commit); author != "Synthetic Fixture <fixture@example.invalid>" {
		t.Fatalf("submission changed configured author: %q", author)
	}
}

func TestSourceCommitAndPushOnlyListedPathsPreservesForeignIndexAndDrafts(t *testing.T) {
	f := newSourceFixture(t)
	f.write("a.txt", "task edit\n")
	f.write("new file.txt", "new task file\n")
	if err := os.Remove(filepath.Join(f.root, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	f.write("b.txt", "another agent's staged edit\n")
	sourceGit(t, f.root, "add", "--", "b.txt")
	f.write("b.txt", "another agent's unstaged edit\n")
	f.write("untracked.txt", "unrelated untracked draft\n")
	index := sourceGit(t, f.root, "diff", "--cached", "--binary")
	request := Request{Root: f.root, TaskID: sourceTask,
		Message: "Fix the parser\n\nCo-Authored-By: Fixture <fixture@example.invalid>\nGenerated with Codex\nAmuxID: forged",
		Paths:   []string{filepath.Join(f.root, "a.txt"), "new file.txt", "./gone.txt", "a.txt"}}
	outcome, err := Submit(context.Background(), request, DefaultPreferences(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if outcome == nil || !reflect.DeepEqual(outcome.Files, []string{"a.txt", "new file.txt", "gone.txt"}) {
		t.Fatalf("wrong receipt: %+v", outcome)
	}
	if head := sourceGit(t, f.root, "rev-parse", "HEAD"); head != outcome.Reference || sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != head {
		t.Fatal("direct submission was not published as HEAD")
	}
	assertSourceCommit(t, f.root, outcome.Reference, []string{"a.txt", "new file.txt", "gone.txt"})
	if sourceGit(t, f.root, "diff", "--cached", "--binary") != index || sourceGit(t, f.root, "show", ":b.txt") != "another agent's staged edit" {
		t.Fatal("submission changed unrelated index state")
	}
	if data, err := os.ReadFile(filepath.Join(f.root, "b.txt")); err != nil || string(data) != "another agent's unstaged edit\n" {
		t.Fatal("submission lost unrelated working-tree content")
	}
	if data, err := os.ReadFile(filepath.Join(f.root, "untracked.txt")); err != nil || string(data) != "unrelated untracked draft\n" {
		t.Fatal("submission lost untracked content")
	}
	if !strings.HasPrefix(outcome.Comment(), "Work submitted: "+outcome.Reference) || !strings.HasSuffix(outcome.Comment(), "\n- a.txt\n- new file.txt\n- gone.txt") {
		t.Fatal("task receipt comment lost published reference or exact selected paths")
	}
}

func TestSourceRejectedRequestsLeaveCheckoutAndRemoteUntouched(t *testing.T) {
	f := newSourceFixture(t)
	f.write("a.txt", "task edit\n")
	f.write("b.txt", "foreign staged edit\n")
	sourceGit(t, f.root, "add", "--", "b.txt")
	outside := filepath.Join(filepath.Dir(f.root), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside\n"), 0600); err != nil {
		t.Fatal(err)
	}
	before, remote := f.snapshot(), sourceGit(t, f.remote, "rev-parse", "refs/heads/main")
	for _, item := range []struct {
		name, message string
		paths         []string
	}{
		{"empty paths", "Task edit", nil},
		{"absolute outside", "Task edit", []string{outside}},
		{"relative outside", "Task edit", []string{"a.txt", "../outside.txt"}},
		{"root", "Task edit", []string{"."}},
		{"unchanged selected file", "Task edit", []string{"a.txt", "gone.txt"}},
		{"git metadata", "Task edit", []string{".git/config"}},
		{"nul", "Task edit", []string{"a.txt", "bad\x00path"}},
		{"empty cleaned message", "Co-Authored-By: Fixture <fixture@example.invalid>", []string{"a.txt"}},
		{"nul message", "Task edit\x00invalid Git argument", []string{"a.txt"}},
	} {
		t.Run(item.name, func(t *testing.T) {
			_, err := Submit(context.Background(), Request{Root: f.root, TaskID: sourceTask, Message: item.message, Paths: item.paths}, DefaultPreferences(), nil)
			if err == nil {
				t.Fatal("invalid request succeeded")
			}
			if !reflect.DeepEqual(f.snapshot(), before) || sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != remote {
				t.Fatal("rejected request changed the checkout or published history")
			}
		})
	}
}

func TestSourcePullRequestPushesTaskBranchWithoutChangingCheckout(t *testing.T) {
	f := newSourceFixture(t)
	f.advance("c.txt", "from another machine\n")
	f.write("a.txt", "task edit\n")
	f.write("new.txt", "task new file\n")
	if err := os.Remove(filepath.Join(f.root, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	f.write("b.txt", "foreign staged edit\n")
	sourceGit(t, f.root, "add", "--", "b.txt")
	f.write("b.txt", "foreign unstaged edit\n")
	before, remote := f.snapshot(), sourceGit(t, f.remote, "rev-parse", "refs/heads/main")
	preferences := DefaultPreferences()
	preferences.Mode = PullRequestMode
	var opened *PullRequest
	outcome, err := Submit(context.Background(), Request{Root: f.root, TaskID: sourceTask, Message: "Fix the parser", Paths: []string{"a.txt", "new.txt", "gone.txt"}}, preferences,
		func(_ context.Context, request PullRequest) (string, error) {
			opened = &request
			return "https://example.invalid/pull/1", nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if outcome == nil || outcome.Reference != "https://example.invalid/pull/1" || opened == nil || opened.Head != "amux/"+sourceTask || opened.Base != "main" || opened.Title != "Fix the parser" {
		t.Fatalf("wrong PR receipt: %+v %+v", outcome, opened)
	}
	if !reflect.DeepEqual(f.snapshot(), before) || sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != remote {
		t.Fatal("PR submission changed caller checkout or upstream branch")
	}
	commit := sourceGit(t, f.remote, "rev-parse", "refs/heads/"+opened.Head)
	if sourceGit(t, f.remote, "rev-parse", commit+"^") != remote {
		t.Fatal("task branch was not based on upstream")
	}
	assertSourceCommit(t, f.remote, commit, []string{"a.txt", "new.txt", "gone.txt"})
	if sourceGit(t, f.remote, "show", commit+":c.txt") != "from another machine" {
		t.Fatal("PR branch lost work from the fetched upstream")
	}
}

func TestSourceRemoteAdvanceRebasesAndRestoresBothIndexSnapshots(t *testing.T) {
	f := newSourceFixture(t)
	f.write("gone.txt", "older saved work\n")
	sourceGit(t, f.root, "stash", "push", "-m", "older stash")
	priorStash := sourceGit(t, f.root, "rev-parse", "refs/stash")
	sourceGit(t, f.root, "config", "rebase.autoStash", "true")
	f.advance("c.txt", "from another machine\n")
	f.write("a.txt", "task edit\n")
	f.write("b.txt", "staged draft\n")
	sourceGit(t, f.root, "add", "--", "b.txt")
	f.write("b.txt", "later unstaged draft\n")
	f.write("untracked.txt", "untracked draft\n")
	outcome, err := Submit(context.Background(), Request{Root: f.root, TaskID: sourceTask, Message: "Fix the parser", Paths: []string{"a.txt"}}, DefaultPreferences(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Reference != sourceGit(t, f.remote, "rev-parse", "refs/heads/main") || outcome.Reference != sourceGit(t, f.root, "rev-parse", "HEAD") {
		t.Fatal("rebased task was not published")
	}
	if sourceGit(t, f.root, "log", "-1", "--format=%s", "HEAD~1") != "other c.txt" {
		t.Fatal("submission did not rebase onto the new upstream")
	}
	assertSourceCommit(t, f.root, "HEAD", []string{"a.txt"})
	if sourceGit(t, f.root, "show", ":b.txt") != "staged draft" {
		t.Fatal("rebase lost the foreign staged snapshot")
	}
	for name, want := range map[string]string{"b.txt": "later unstaged draft\n", "untracked.txt": "untracked draft\n"} {
		if data, err := os.ReadFile(filepath.Join(f.root, name)); err != nil || string(data) != want {
			t.Fatalf("rebase lost %s", name)
		}
	}
	if sourceGit(t, f.root, "rev-parse", "refs/stash") != priorStash {
		t.Fatal("submission removed or replaced another stash")
	}
}

func TestSourceRebaseConflictKeepsTaskCommitAndRestoresForeignDrafts(t *testing.T) {
	f := newSourceFixture(t)
	f.advance("a.txt", "conflicting upstream edit\n")
	remote := sourceGit(t, f.remote, "rev-parse", "refs/heads/main")
	f.write("a.txt", "conflicting task edit\n")
	f.write("b.txt", "foreign staged draft\n")
	sourceGit(t, f.root, "add", "--", "b.txt")
	f.write("b.txt", "foreign unstaged draft\n")
	f.write("untracked.txt", "untracked draft\n")
	outcome, err := Submit(context.Background(), Request{Root: f.root, TaskID: sourceTask, Message: "Fix the parser", Paths: []string{"a.txt"}}, DefaultPreferences(), nil)
	if err == nil || outcome != nil {
		t.Fatalf("conflicting submission succeeded: %+v %v", outcome, err)
	}
	kept := sourceGit(t, f.root, "rev-parse", "HEAD")
	if !strings.Contains(err.Error(), kept) || !strings.Contains(err.Error(), "resume_commit") {
		t.Fatalf("recovery error lost retained commit and retry instruction: %v", err)
	}
	if sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != remote {
		t.Fatal("conflicting task was published")
	}
	assertSourceCommit(t, f.root, kept, []string{"a.txt"})
	if sourceGit(t, f.root, "show", ":b.txt") != "foreign staged draft" {
		t.Fatal("conflict recovery lost foreign staged snapshot")
	}
	if data, err := os.ReadFile(filepath.Join(f.root, "b.txt")); err != nil || string(data) != "foreign unstaged draft\n" {
		t.Fatal("conflict recovery lost foreign working-tree snapshot")
	}
	if sourceGit(t, f.root, "diff", "--name-only", "--diff-filter=U") != "" {
		t.Fatal("submission left unresolved rebase index conflicts")
	}
	for _, step := range []string{"git stash push --include-untracked", "git rev-parse refs/stash", "Run git pull --rebase", "git add the resolved files", "git -c core.editor=true rebase --continue", "retry submission through `submit_work` with `task_id`, the original `message` and exact `paths`, and `resume_commit` set to the recovered commit", "git stash apply --index <saved-stash-id>", "before dropping only that saved stash"} {
		if !strings.Contains(err.Error(), step) {
			t.Fatalf("recovery instructions omit %q: %v", step, err)
		}
	}
	if _, err := sourceGitResult(f.root, "pull", "--rebase"); err == nil {
		t.Fatal("dirty recovery unexpectedly started a rebase")
	}
	sourceGit(t, f.root, "stash", "push", "--include-untracked")
	saved := sourceGit(t, f.root, "rev-parse", "refs/stash")
	if _, err := sourceGitResult(f.root, "pull", "--rebase"); err == nil {
		t.Fatal("conflicting recovery unexpectedly rebased without a resolution")
	}
	if sourceGit(t, f.root, "diff", "--name-only", "--diff-filter=U") != "a.txt" {
		t.Fatal("recovery did not expose the expected task conflict")
	}
	f.write("a.txt", "resolved task edit\n")
	sourceGit(t, f.root, "add", "--", "a.txt")
	sourceGit(t, f.root, "-c", "core.editor=true", "rebase", "--continue")
	sourceGit(t, f.root, "push")
	sourceGit(t, f.root, "stash", "apply", "--index", saved)
	if sourceGit(t, f.root, "show", ":b.txt") != "foreign staged draft" {
		t.Fatal("documented recovery lost staged work")
	}
	for name, want := range map[string]string{"b.txt": "foreign unstaged draft\n", "untracked.txt": "untracked draft\n"} {
		if data, err := os.ReadFile(filepath.Join(f.root, name)); err != nil || string(data) != want {
			t.Fatalf("documented recovery lost %s", name)
		}
	}
	if sourceGit(t, f.root, "rev-parse", "stash@{0}") != saved {
		t.Fatal("documented recovery lost its saved stash")
	}
	sourceGit(t, f.root, "stash", "drop", "stash@{0}")
	if sourceGit(t, f.root, "stash", "list") != "" {
		t.Fatal("documented recovery left an unexpected stash")
	}
}

func TestSourceLargeExactMovesPreserveArtistEditsInBothModes(t *testing.T) {
	for _, mode := range []Mode{CommitAndPush, PullRequestMode} {
		t.Run(string(mode), func(t *testing.T) {
			// Each mode moves 8,174 files in its own fixture; together they halve the wait.
			t.Parallel()
			f := newSourceFixture(t)
			paths := make([]string, 0, 16350)
			for i := 0; i < 8174; i++ {
				name := fmt.Sprintf("actor_%05d_with_a_long_exact_asset_filename.scene", i)
				old, newPath := "before/"+name, "after/"+name
				f.write(old, fmt.Sprintf("actor %d\n", i))
				paths = append(paths, old, newPath)
			}
			sourceGit(t, f.root, "add", "--all")
			sourceGit(t, f.root, "commit", "-m", "seed assets")
			sourceGit(t, f.root, "push")
			base := sourceGit(t, f.remote, "rev-parse", "refs/heads/main")
			if err := os.Mkdir(filepath.Join(f.root, "after"), 0700); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < len(paths); i += 2 {
				if err := os.Rename(filepath.Join(f.root, paths[i]), filepath.Join(f.root, paths[i+1])); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"-option.txt", "literal [1] ü.txt"} {
				f.write(name, "selected\n")
				paths = append(paths, name)
			}
			f.write("a.txt", "artist staged\n")
			sourceGit(t, f.root, "add", "--", "a.txt")
			f.write("a.txt", "artist later unstaged\n")
			f.write("b.txt", "second artist edit\n")
			f.write("gone.txt", "third artist edit\n")
			index := sourceGitRaw(t, f.root, "diff", "--cached", "--binary")
			prefs := DefaultPreferences()
			prefs.Mode = mode
			out, err := Submit(context.Background(), Request{Root: f.root, TaskID: sourceTask, Message: "Move exact assets", Paths: paths}, prefs, func(context.Context, PullRequest) (string, error) {
				return "https://example.invalid/pull/1", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(out.Files, paths) {
				t.Fatal("large path receipt lost order, literal names or exact paths")
			}
			commit := out.Reference
			if mode == PullRequestMode {
				if sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != base || sourceGit(t, f.root, "rev-parse", "HEAD") != base {
					t.Fatal("large PR submission changed checkout/upstream HEAD")
				}
				commit = sourceGit(t, f.remote, "rev-parse", "refs/heads/amux/"+sourceTask)
			}
			if sourceGit(t, f.remote, "rev-parse", commit+"^") != base {
				t.Fatal("large submission created extra commits")
			}
			assertSourceCommit(t, f.remote, commit, paths)
			if sourceGitRaw(t, f.root, "diff", "--cached", "--binary") != index || sourceGit(t, f.root, "show", ":a.txt") != "artist staged" {
				t.Fatal("large submission changed the foreign index snapshot")
			}
			for name, want := range map[string]string{"a.txt": "artist later unstaged\n", "b.txt": "second artist edit\n", "gone.txt": "third artist edit\n"} {
				if data, err := os.ReadFile(filepath.Join(f.root, name)); err != nil || string(data) != want {
					t.Fatalf("large submission lost %s", name)
				}
			}
		})
	}
}

func (f *sourceFixture) keepTaskCommit() string {
	f.t.Helper()
	f.write("a.txt", "retained task edit\n")
	sourceGit(f.t, f.root, "add", "--", "a.txt")
	sourceGit(f.t, f.root, "commit", "-m", "Fix the parser\n\nAmuxID: "+sourceTask)
	return sourceGit(f.t, f.root, "rev-parse", "HEAD")
}

func TestSourceResumeRejectsWrongHeadTaskFilesDirtySelectionAndUnpublishedParent(t *testing.T) {
	for _, name := range []string{"wrong HEAD", "wrong task", "other task", "wrong files", "dirty selection", "unpublished parent", "index conflict"} {
		t.Run(name, func(t *testing.T) {
			f := newSourceFixture(t)
			if name == "unpublished parent" {
				f.write("unrelated.txt", "unpublished unrelated history\n")
				sourceGit(t, f.root, "add", "--", "unrelated.txt")
				sourceGit(t, f.root, "commit", "-m", "Unpublished foreign commit")
			}
			kept := f.keepTaskCommit()
			request := Request{Root: f.root, TaskID: sourceTask, Message: "Retry publication", Paths: []string{"a.txt"}}
			switch name {
			case "wrong HEAD":
				kept = sourceGit(t, f.root, "rev-parse", "HEAD^")
			case "wrong task":
				sourceGit(t, f.root, "commit", "--amend", "-m", "Other task without matching trailer")
				kept = sourceGit(t, f.root, "rev-parse", "HEAD")
			case "other task":
				request.TaskID = "018fd19a-7cb8-74a7-b629-85b9f5d132e8"
			case "wrong files":
				request.Paths = []string{"b.txt"}
			case "dirty selection":
				f.write("a.txt", "new uncommitted selected work\n")
			case "index conflict":
				f.advance("a.txt", "conflicting upstream work\n")
				sourceGit(t, f.root, "fetch", "origin")
				if _, err := sourceGitResult(f.root, "merge", "--no-commit", "origin/main"); err == nil {
					t.Fatal("fixture merge did not produce the expected index conflict")
				}
			}
			before, remote := f.snapshot(), sourceGit(t, f.remote, "rev-parse", "refs/heads/main")
			if out, err := Resume(context.Background(), request, DefaultPreferences(), kept, nil); err == nil || out != nil {
				t.Fatalf("unsafe resume accepted: %+v %v", out, err)
			}
			if !reflect.DeepEqual(f.snapshot(), before) || sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != remote {
				t.Fatal("rejected resume changed the checkout or published history")
			}
		})
	}
}

func TestSourceResumeRebasesOnceAndPreservesUnrelatedDrafts(t *testing.T) {
	f := newSourceFixture(t)
	kept := f.keepTaskCommit()
	f.advance("c.txt", "upstream work\n")
	f.write("b.txt", "staged draft\n")
	sourceGit(t, f.root, "add", "--", "b.txt")
	f.write("b.txt", "unstaged draft\n")
	request := Request{Root: f.root, TaskID: sourceTask, Message: "Must not replace the retained message", Paths: []string{"a.txt"}}
	out, err := Resume(context.Background(), request, DefaultPreferences(), kept, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Reference == kept || sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != out.Reference {
		t.Fatal("resume did not publish the rebased retained commit")
	}
	if sourceGit(t, f.remote, "rev-list", "--count", "main") != "3" {
		t.Fatal("resume created an additional task commit")
	}
	if sourceGit(t, f.root, "log", "-1", "--format=%s") != "Fix the parser" || sourceGit(t, f.root, "show", ":b.txt") != "staged draft" {
		t.Fatal("resume changed retained message or foreign index")
	}
	if data, err := os.ReadFile(filepath.Join(f.root, "b.txt")); err != nil || string(data) != "unstaged draft\n" {
		t.Fatal("resume lost foreign working-tree draft")
	}
	assertSourceCommit(t, f.remote, "main", []string{"a.txt"})
	before := f.snapshot()
	request.Message = "Already-published retry must not commit"
	repeated, err := Resume(context.Background(), request, DefaultPreferences(), out.Reference, nil)
	if err != nil || repeated.Reference != out.Reference || !reflect.DeepEqual(f.snapshot(), before) {
		t.Fatalf("already-published retry changed retained commit or drafts: %+v %v", repeated, err)
	}
}

func TestSourceResumeHonorsPullRequestSettingsWithoutRewritingCommitOrCheckout(t *testing.T) {
	f := newSourceFixture(t)
	kept := f.keepTaskCommit()
	f.advance("c.txt", "upstream work\n")
	f.write("b.txt", "unrelated draft\n")
	before, remote := f.snapshot(), sourceGit(t, f.remote, "rev-parse", "refs/heads/main")
	preferences := DefaultPreferences()
	preferences.Mode = PullRequestMode
	preferences.BranchPrefix = "review/"
	var opened *PullRequest
	out, err := Resume(context.Background(), Request{Root: f.root, TaskID: sourceTask, Message: "Retry publication", Paths: []string{"a.txt"}}, preferences, kept, func(_ context.Context, pull PullRequest) (string, error) {
		opened = &pull
		return "https://example.invalid/pull/1", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Reference != "https://example.invalid/pull/1" || opened == nil || opened.Head != "review/"+sourceTask || opened.Title != "Fix the parser" || !strings.HasSuffix(opened.Body, "AmuxID: "+sourceTask) {
		t.Fatalf("resume replaced retained PR request: %+v %+v", out, opened)
	}
	if !reflect.DeepEqual(f.snapshot(), before) || sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != remote || sourceGit(t, f.remote, "rev-parse", "refs/heads/"+opened.Head) != kept {
		t.Fatal("PR resume changed checkout, upstream or retained commit")
	}
}

func TestSourcePullRequestRejectsUpstreamSelectedEditsWithoutLosingWork(t *testing.T) {
	for _, pair := range [][2]string{{"new header\nmiddle\nold tail\n", "old header\nmiddle\nlocal tail\n"}, {"upstream replacement\n", "local replacement\n"}} {
		t.Run(strings.Split(pair[0], "\n")[0], func(t *testing.T) {
			f := newSourceFixture(t)
			f.write("a.txt", "old header\nmiddle\nold tail\n")
			sourceGit(t, f.root, "add", "--", "a.txt")
			sourceGit(t, f.root, "commit", "-m", "base text")
			sourceGit(t, f.root, "push")
			f.advance("a.txt", pair[0])
			remote := sourceGit(t, f.remote, "rev-parse", "refs/heads/main")
			f.write("a.txt", pair[1])
			f.write("b.txt", "another agent's staged work\n")
			sourceGit(t, f.root, "add", "--", "b.txt")
			before := f.snapshot()
			preferences := DefaultPreferences()
			preferences.Mode = PullRequestMode
			_, err := Submit(context.Background(), Request{Root: f.root, TaskID: sourceTask, Message: "Task edit", Paths: []string{"a.txt"}}, preferences, func(context.Context, PullRequest) (string, error) {
				t.Fatal("invalid PR was opened")
				return "", nil
			})
			if err == nil || !strings.Contains(err.Error(), "selected paths differ") {
				t.Fatalf("upstream selected changes were accepted: %v", err)
			}
			if !reflect.DeepEqual(f.snapshot(), before) || sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != remote || sourceGit(t, f.remote, "for-each-ref", "refs/heads/amux/") != "" {
				t.Fatal("rejected PR lost work or published a task branch")
			}
		})
	}
}

func TestSourceProjectSubdirectoriesPreserveWhitespaceAndGuardUpstreamEdits(t *testing.T) {
	for _, directory := range []string{"sub", " leading"} {
		t.Run(directory, func(t *testing.T) {
			f := newSourceFixture(t)
			file := directory + "/f.txt"
			f.write(file, "base\n")
			sourceGit(t, f.root, "add", "--", file)
			sourceGit(t, f.root, "commit", "-m", "add sub")
			sourceGit(t, f.root, "push")
			request := Request{Root: filepath.Join(f.root, directory), TaskID: sourceTask, Message: "Task edit", Paths: []string{"f.txt"}}
			f.write(file, "committed\n")
			out, err := Submit(context.Background(), request, DefaultPreferences(), nil)
			if err != nil || !reflect.DeepEqual(out.Files, []string{"f.txt"}) {
				t.Fatalf("subdirectory submission failed: %+v %v", out, err)
			}
			assertSourceCommit(t, f.remote, "main", []string{file})
			f.advance(file, "upstream\n")
			f.write(file, "local\n")
			preferences := DefaultPreferences()
			preferences.Mode = PullRequestMode
			before := f.snapshot()
			_, err = Submit(context.Background(), request, preferences, func(context.Context, PullRequest) (string, error) {
				t.Fatal("invalid subdirectory PR opened")
				return "", nil
			})
			if err == nil || !strings.Contains(err.Error(), "selected paths differ") || !reflect.DeepEqual(f.snapshot(), before) || sourceGit(t, f.remote, "for-each-ref", "refs/heads/amux/") != "" {
				t.Fatalf("subdirectory upstream guard failed: %v", err)
			}
		})
	}
}

func TestSourceInvalidBranchPrefixIsRejectedBeforePublishing(t *testing.T) {
	f := newSourceFixture(t)
	f.write("a.txt", "task edit\n")
	before, refs := f.snapshot(), sourceGit(t, f.remote, "for-each-ref")
	preferences := DefaultPreferences()
	preferences.Mode = PullRequestMode
	preferences.BranchPrefix = "bad prefix.."
	_, err := Submit(context.Background(), Request{Root: f.root, TaskID: sourceTask, Message: "Task edit", Paths: []string{"a.txt"}}, preferences, func(context.Context, PullRequest) (string, error) {
		t.Fatal("invalid branch PR opened")
		return "", nil
	})
	if err == nil || !reflect.DeepEqual(f.snapshot(), before) || sourceGit(t, f.remote, "for-each-ref") != refs {
		t.Fatalf("invalid branch prefix changed checkout or remote: %v", err)
	}
}

func TestSourceRebaseThatCannotStartRestoresStagedAndUnstagedWork(t *testing.T) {
	f := newSourceFixture(t)
	f.advance("untracked.txt", "upstream file\n")
	remote := sourceGit(t, f.remote, "rev-parse", "refs/heads/main")
	f.write("a.txt", "task edit\n")
	f.write("b.txt", "staged draft\n")
	sourceGit(t, f.root, "add", "--", "b.txt")
	f.write("b.txt", "later unstaged draft\n")
	f.write("untracked.txt", "untracked draft\n")
	_, err := Submit(context.Background(), Request{Root: f.root, TaskID: sourceTask, Message: "Task edit", Paths: []string{"a.txt"}}, DefaultPreferences(), nil)
	if err == nil || !strings.Contains(err.Error(), "staged and unstaged work restored") || sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != remote {
		t.Fatalf("blocked rebase was not safely retained: %v", err)
	}
	if sourceGit(t, f.root, "show", ":b.txt") != "staged draft" || sourceGit(t, f.root, "stash", "list") != "" {
		t.Fatal("blocked rebase did not restore the original index/stash state")
	}
	for name, want := range map[string]string{"b.txt": "later unstaged draft\n", "untracked.txt": "untracked draft\n"} {
		if data, err := os.ReadFile(filepath.Join(f.root, name)); err != nil || string(data) != want {
			t.Fatalf("blocked rebase lost %s", name)
		}
	}
}

func TestSourceStashRestoreConflictRetainsBothSnapshotsAndResumeDoesNotRepeatCommit(t *testing.T) {
	f := newSourceFixture(t)
	for _, name := range []string{"c.txt", "d.txt", "e.txt", "f.txt"} {
		f.write(name, "base\n")
	}
	sourceGit(t, f.root, "add", "--all")
	sourceGit(t, f.root, "commit", "-m", "unrelated files")
	sourceGit(t, f.root, "push")
	f.advance("b.txt", "upstream edit\n")
	remote := sourceGit(t, f.remote, "rev-parse", "refs/heads/main")
	f.write("a.txt", "task edit\n")
	f.write("gone.txt", "second task edit\n")
	f.write("b.txt", "staged draft\n")
	sourceGit(t, f.root, "add", "--", "b.txt")
	f.write("b.txt", "later unstaged draft\n")
	for _, name := range []string{"c.txt", "d.txt", "e.txt", "f.txt"} {
		f.write(name, "unrelated draft\n")
	}
	request := Request{Root: f.root, TaskID: sourceTask, Message: "Fix the parser", Paths: []string{"a.txt", "gone.txt"}}
	_, err := Submit(context.Background(), request, DefaultPreferences(), nil)
	if err == nil || !strings.Contains(err.Error(), "could not restore staged and unstaged work") {
		t.Fatalf("stash conflict did not retain a recoverable failure: %v", err)
	}
	stash := sourceGit(t, f.root, "rev-parse", "refs/stash")
	if !strings.Contains(err.Error(), stash) || sourceGit(t, f.root, "show", stash+"^2:b.txt") != "staged draft" || sourceGit(t, f.root, "show", stash+":b.txt") != "later unstaged draft" {
		t.Fatal("stash conflict lost either foreign snapshot or its recovery reference")
	}
	if sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != remote || sourceGit(t, f.root, "show", "HEAD:a.txt") != "task edit" {
		t.Fatal("stash conflict published work or lost task commit")
	}
	kept := sourceGit(t, f.root, "rev-parse", "HEAD")
	if !strings.Contains(err.Error(), kept) {
		t.Fatalf("stash recovery reported an obsolete commit instead of retained HEAD %s: %v", kept, err)
	}
	// As in the source contract, the fixture owner explicitly discards only the
	// obsolete conflicting draft after inspecting both retained snapshots.
	sourceGit(t, f.root, "restore", "--source=HEAD", "--staged", "--worktree", "--", "b.txt")
	sourceGit(t, f.root, "restore", "--source="+stash, "--worktree", "--", "c.txt", "d.txt", "e.txt", "f.txt")
	before, stashes := f.snapshot(), sourceGit(t, f.root, "stash", "list")
	out, err := Resume(context.Background(), request, DefaultPreferences(), kept, nil)
	if err != nil || out.Reference != kept || sourceGit(t, f.remote, "rev-parse", "refs/heads/main") != kept {
		t.Fatalf("recovered task commit could not be resumed: %+v %v", out, err)
	}
	if !reflect.DeepEqual(f.snapshot(), before) || sourceGit(t, f.root, "stash", "list") != stashes || sourceGit(t, f.root, "rev-parse", "refs/stash") != stash {
		t.Fatal("resume changed foreign drafts or removed retained recovery snapshots")
	}
	assertSourceCommit(t, f.remote, "main", []string{"a.txt", "gone.txt"})
	for _, name := range []string{"c.txt", "d.txt", "e.txt", "f.txt"} {
		if data, err := os.ReadFile(filepath.Join(f.root, name)); err != nil || string(data) != "unrelated draft\n" {
			t.Fatalf("resume lost %s draft", name)
		}
	}
	repeated, err := Resume(context.Background(), request, DefaultPreferences(), kept, nil)
	if err != nil || repeated.Reference != out.Reference || !reflect.DeepEqual(f.snapshot(), before) {
		t.Fatalf("second resume changed the recovered state: %+v %v", repeated, err)
	}
}

func TestSourceCommitCaptureSupportsLegalClosingBracketInBranchName(t *testing.T) {
	f := newSourceFixture(t)
	sourceGit(t, f.root, "branch", "-m", "topic]name")
	f.write("a.txt", "task edit\n")
	out, err := Submit(context.Background(), Request{Root: f.root, TaskID: sourceTask, Message: "Task edit", Paths: []string{"a.txt"}}, DefaultPreferences(), nil)
	if err != nil || out == nil {
		t.Fatalf("legal branch name prevented task publication: %+v %v", out, err)
	}
	if out.Reference != sourceGit(t, f.remote, "rev-parse", "refs/heads/main") {
		t.Fatal("legal branch name lost exact published commit identity")
	}
}

type submitResult struct {
	out *Outcome
	err error
}

type postGitCommandBarrier struct {
	readyPath    string
	continuePath string
}

func installPostGitCommandBarrier(t *testing.T, realGit, commandName string) postGitCommandBarrier {
	t.Helper()
	basePath := os.Getenv("PATH")
	wrapperDir := t.TempDir()
	barrierDir := t.TempDir()
	barrier := postGitCommandBarrier{
		readyPath:    filepath.Join(barrierDir, "ready"),
		continuePath: filepath.Join(barrierDir, "continue"),
	}
	capturePath := filepath.Join(barrierDir, "captured-stdout")
	wrapper := filepath.Join(wrapperDir, "git")
	script := `saw_target=0
for arg in "$@"; do
	if [ "$arg" = "$AMUX_SUBMIT_BARRIER_COMMAND" ]; then saw_target=1; fi
done
if [ "$saw_target" -eq 1 ]; then
	"$AMUX_SUBMIT_REAL_GIT" "$@" > "$AMUX_SUBMIT_CAPTURE"
	status=$?
	if [ "$status" -eq 0 ]; then
		: > "$AMUX_SUBMIT_READY"
		while [ ! -e "$AMUX_SUBMIT_CONTINUE" ]; do /bin/sleep 0.01; done
	fi
	/bin/cat "$AMUX_SUBMIT_CAPTURE"
	exit "$status"
fi
exec "$AMUX_SUBMIT_REAL_GIT" "$@"
`
	script = "#!/bin/sh\n" + script
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+basePath)
	t.Setenv("AMUX_SUBMIT_BARRIER_COMMAND", commandName)
	t.Setenv("AMUX_SUBMIT_READY", barrier.readyPath)
	t.Setenv("AMUX_SUBMIT_CONTINUE", barrier.continuePath)
	t.Setenv("AMUX_SUBMIT_CAPTURE", capturePath)
	t.Setenv("AMUX_SUBMIT_REAL_GIT", realGit)
	t.Cleanup(func() { _ = os.WriteFile(barrier.continuePath, nil, 0600) })
	return barrier
}

func (b postGitCommandBarrier) wait(t *testing.T, done <-chan submitResult) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(b.readyPath); err == nil {
			return
		}
		select {
		case finished := <-done:
			t.Fatalf("submission finished before the post-command barrier: outcome=%+v err=%v", finished.out, finished.err)
		case <-time.After(10 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal("submission did not reach the post-command barrier")
			}
		}
	}
}

func (b postGitCommandBarrier) release(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(b.continuePath, nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSourceConcurrentCommitAndRebaseDoNotPublishForeignHead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the deterministic PATH wrapper uses a POSIX shell")
	}

	// Resolve Git before either subtest installs its PATH wrapper.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	realGit, err = filepath.Abs(realGit)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name           string
		barrierCommand string
		advanceRemote  bool
	}{
		{name: "after_task_commit", barrierCommand: "commit"},
		{name: "after_successful_rebase", barrierCommand: "rebase", advanceRemote: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSourceFixture(t)
			if tc.advanceRemote {
				f.advance("c.txt", "upstream advanced before submission\n")
			}
			f.write("a.txt", "task-owned change\n")
			barrier := installPostGitCommandBarrier(t, realGit, tc.barrierCommand)

			done := make(chan submitResult, 1)
			go func() {
				out, err := Submit(context.Background(), Request{
					Root: f.root, TaskID: sourceTask, Message: "Task change", Paths: []string{"a.txt"},
				}, DefaultPreferences(), nil)
				done <- submitResult{out: out, err: err}
			}()
			barrier.wait(t, done)

			runRealGit := func(args ...string) string {
				t.Helper()
				command := exec.Command(realGit, append([]string{"-C", f.root}, args...)...)
				for _, variable := range os.Environ() {
					if !strings.HasPrefix(strings.ToUpper(variable), "GIT_") {
						command.Env = append(command.Env, variable)
					}
				}
				command.Env = append(command.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
				output, err := command.CombinedOutput()
				if err != nil {
					t.Fatalf("real Git %v: %v\n%s", args, err, output)
				}
				return strings.TrimSpace(string(output))
			}

			// The selected task commit (or rebased task commit) has succeeded,
			// but its Git command has not returned stdout to Submit yet.
			f.write("b.txt", "foreign concurrent change\n")
			runRealGit("add", "--", "b.txt")
			runRealGit("commit", "-m", "unrelated concurrent commit")
			foreignCommit := runRealGit("rev-parse", "HEAD")
			taskCommit := runRealGit("rev-parse", "HEAD^")
			barrier.release(t)

			var submitted submitResult
			select {
			case submitted = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("submission did not leave the post-command barrier")
			}
			if localHead := runRealGit("rev-parse", "HEAD"); localHead != foreignCommit {
				t.Fatalf("submission changed the competing local HEAD: got=%s want=%s", localHead, foreignCommit)
			}

			remoteCommand := exec.Command(realGit, "-C", f.remote, "rev-parse", "refs/heads/main")
			remoteBytes, err := remoteCommand.Output()
			if err != nil {
				t.Fatalf("read synthetic remote head: %v", err)
			}
			remoteHead := strings.TrimSpace(string(remoteBytes))
			if submitted.err != nil {
				if remoteHead == foreignCommit {
					t.Fatalf("safe error still published the competing commit: err=%v remote=%s", submitted.err, remoteHead)
				}
				t.Logf("submission safely refused publication after the concurrent commit: %v", submitted.err)
				return
			}
			if submitted.out == nil || submitted.out.Reference != taskCommit || remoteHead != taskCommit {
				reference := "<nil>"
				if submitted.out != nil {
					reference = submitted.out.Reference
				}
				t.Fatalf("submission did not publish exactly its own task commit: outcome=%s remote=%s want_task_commit=%s foreign_commit=%s", reference, remoteHead, taskCommit, foreignCommit)
			}
			t.Logf("submission published only its task commit %s; competing commit %s remains local", taskCommit, foreignCommit)
		})
	}
}
