package project

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Rust: tests/project_identity_contract.rs::upstream_and_checkout_directory_define_identity.
func TestCheckoutIdentity(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	baseline, err := FromParts(first, "git@github.com:Nitecon/AMUX.git")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, dir, remote, project string
		same                       bool
	}{
		{name: "equivalent HTTPS origin", dir: first, remote: "https://github.com/nitecon/amux", project: "amux", same: true},
		{name: "different directory", dir: second, remote: "https://github.com/nitecon/amux", project: "amux"},
		{name: "different repository", dir: first, remote: "https://github.com/nitecon/SRE.git", project: "sre"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromParts(tt.dir, tt.remote)
			if err != nil {
				t.Fatal(err)
			}
			if got.GatewayProject != tt.project || (got.ID == baseline.ID) != tt.same {
				t.Errorf("checkout identity\n Recv: project=%q same ID=%v\n Want: project=%q same ID=%v", got.GatewayProject, got.ID == baseline.ID, tt.project, tt.same)
			}
			if tt.same && (got != baseline || got.SessionID("codex-1") != baseline.SessionID("codex-1")) {
				t.Errorf("equivalent identity\n Recv: %#v\n Want: %#v", got, baseline)
			}
		})
	}
	for _, name := range []string{"codex-2", "claude-1"} {
		t.Run(name, func(t *testing.T) {
			if got, wantDifferent := baseline.SessionID(name), baseline.SessionID("codex-1"); got == wantDifferent {
				t.Errorf("session namespace collision\n Recv: %q\n Want: distinct from %q", got, wantDifferent)
			}
		})
	}
}

// Golden generated with Python uuid.uuid5 from Rust's exact JSON input format.
func TestUUIDCompatibility(t *testing.T) {
	id := projectID("/tmp/example", "github.com/nitecon/amux")
	if id != "1b97e7a9-372c-57c2-b772-d3d6b90d61e8" {
		t.Fatalf("UUID format changed: %s", id)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture git: %s: %v", output, err)
	}
}

// Rust: tests/project_identity_contract.rs::git_subdirectory_resolves_to_same_checkout
// and directory_without_origin_has_stable_local_identity.
func TestResolveCheckout(t *testing.T) {
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("set AMUX_INTEGRATION=1 to exercise real Git and inherited environment")
	}
	dir := t.TempDir()
	git(t, dir, "init", "--quiet")
	local, err := Resolve(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Resolve(context.Background(), dir)
	if err != nil || local != again || local.Upstream != "" || local.GatewayProject != "" || local.ID == "" {
		t.Fatalf("unstable local identity: %+v, %v", again, err)
	}
	git(t, dir, "remote", "add", "origin", "git@github.com:nitecon/amux.git")
	child := filepath.Join(dir, "subdir")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := Resolve(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	nested, err := Resolve(context.Background(), child)
	if err != nil || root != nested || root.GatewayProject != "amux" {
		t.Fatalf("nested checkout: %+v, %v", nested, err)
	}
	// Inherited Git overrides must not redirect a worker to another checkout.
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "missing"))
	nested, err = Resolve(context.Background(), child)
	if err != nil || root != nested {
		t.Fatalf("inherited Git override: %+v, %v", nested, err)
	}
}

func TestResolveIdentityFromGitObservation(t *testing.T) {
	root, err := CanonicalDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(root, "sub")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, path, origin, upstream string
	}{
		{name: "unbound root", path: root},
		{name: "nested checkout", path: child, origin: "git@github.com:nitecon/amux.git", upstream: "github.com/nitecon/amux"},
		{name: "unsupported origin", path: child, origin: "file:///unsupported"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			observe := func(_ context.Context, directory string, args ...string) (string, error) {
				switch {
				case directory == tt.path && strings.Join(args, " ") == "rev-parse --show-toplevel":
					return root + "\n", nil
				case directory == root && strings.Join(args, " ") == "config --local --get remote.origin.url":
					if tt.origin == "" {
						return "", errors.New("no origin")
					}
					return tt.origin + "\n", nil
				default:
					t.Fatalf("unexpected Git observation in %q: %q", directory, args)
					return "", nil
				}
			}
			want, err := FromParts(root, tt.upstream)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := resolve(t.Context(), tt.path, observe); err != nil || got != want {
				t.Errorf("resolve\n Recv: %+v, %v\n Want: %+v", got, err, want)
			}
			if got, err := resolveCheckout(t.Context(), tt.path, observe); err != nil || got != want {
				t.Errorf("resolveCheckout\n Recv: %+v, %v\n Want: %+v", got, err, want)
			}
		})
	}
}

// Rust: tests/project_identity_contract.rs::symlink_alias_does_not_create_a_second_project.
func TestSymlinkAlias(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink privilege is not guaranteed")
	}
	dir := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	a, err := FromParts(dir, "git@github.com:nitecon/amux.git")
	if err != nil {
		t.Fatal(err)
	}
	b, err := FromParts(alias, "https://github.com/nitecon/amux")
	if err != nil || a != b {
		t.Fatalf("alias identity changed: %+v, %v", b, err)
	}
}

func TestIdentityCompatibilityForHTMLCharacters(t *testing.T) {
	for directory, want := range map[string]string{
		"/tmp/a&b": "50f566ea-9738-5328-b0d8-a6d3cf3f421e",
	} {
		if got := projectID(directory, "github.com/nitecon/amux"); got != want {
			t.Fatalf("identity for %q = %s, want %s", directory, got, want)
		}
	}
}

func TestSessionUUIDCompatibility(t *testing.T) {
	i := Identity{ID: "1b97e7a9-372c-57c2-b772-d3d6b90d61e8"}
	if got := i.SessionID("codex-1"); got != "67df23bf-fc73-582a-b193-090cf4e651d9" {
		t.Fatalf("session UUID changed: %s", got)
	}
}

func TestUnicodeIdentityCompatibility(t *testing.T) {
	if got := projectID("/tmp/a\u2028b", "github.com/nitecon/amux"); got != "b2fa5486-7d5d-5962-8baa-69670fefc7a9" {
		t.Fatalf("Unicode identity changed: %s", got)
	}
	// A literal backslash-u sequence must remain distinct from a Unicode separator.
	if projectID(`/tmp/a\u2028b`, "github.com/nitecon/amux") == projectID("/tmp/a\u2028b", "github.com/nitecon/amux") {
		t.Fatal("escaped path collision")
	}
}

func TestFromPartsPreservesDirectoryComponents(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix component-order semantics")
	}
	root := t.TempDir()
	for _, name := range []string{"selected", "actual/sub"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(name)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	selected, actual := filepath.Join(root, "selected"), filepath.Join(root, "actual")
	if err := os.Symlink(filepath.Join(actual, "sub"), filepath.Join(selected, "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	want, err := FromParts(actual, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{selected + "/alias/..", selected + "/alias/../."} {
		got, err := FromParts(path, "")
		if err != nil || got != want {
			t.Errorf("path=%q got=%+v err=%v want=%+v", path, got, err, want)
		}
	}
	if _, err := FromParts(selected+"/missing/..", ""); err == nil {
		t.Error("missing intermediate directory was ignored")
	}
}

func TestResolveCheckoutUsesFilesystemDirectoryTarget(t *testing.T) {
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("set AMUX_INTEGRATION=1 to exercise real Git through aliased paths")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Unix component-order semantics")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	root := t.TempDir()
	selected, actual := filepath.Join(root, "selected"), filepath.Join(root, "actual")
	for _, dir := range []string{selected, filepath.Join(actual, "sub")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ dir, origin string }{{selected, "https://example.com/team/wrong.git"}, {actual, "https://example.com/team/target.git"}} {
		for _, args := range [][]string{{"init", "-q"}, {"config", "--local", "remote.origin.url", tc.origin}} {
			cmd := exec.Command("git", append([]string{"-C", tc.dir}, args...)...)
			cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %s %v", args, out, err)
			}
		}
	}
	if err := os.Symlink(filepath.Join(actual, "sub"), filepath.Join(selected, "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	want, err := ResolveCheckout(t.Context(), actual)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ResolveCheckout(t.Context(), selected+"/alias/..")
	if err != nil || got != want {
		t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
	}
}

func TestFromPartsRelativeParentWithAliasedPWD(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix PWD alias semantics")
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "cwd-alias")
	if err := os.Symlink(cwd, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	t.Setenv("PWD", alias)
	want, err := FromParts(filepath.Dir(cwd), "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := FromParts("..", "")
	if err != nil || got != want {
		t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
	}
}
