package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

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
