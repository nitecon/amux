package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTraversalPathReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for name, body := range map[string]string{
		"file.txt": "MARK root\n", "branch/file.txt": "MARK branch\n", "branch/nested/deep.txt": "MARK deep\n",
		".ignore": "branch/ignored.txt\n", "branch/ignored.txt": "MARK ancestor ignored\n",
		"branch/.ignore": "local.skip\n", "branch/local.skip": "MARK local ignored\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("branch", "nested"), filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	for _, path := range []string{".", "branch/.", "alias/..", "alias/../.", "alias/../file.txt", "missing/..", root + string(os.PathSeparator) + "alias/.."} {
		for _, kind := range []string{"list", "tree", "grep", "sed"} {
			t.Run(kind+"/"+path, func(t *testing.T) {
				args := []string{kind, path}
				var got string
				var nativeErr error
				switch kind {
				case "list":
					got, nativeErr = List(t.Context(), root, path, false, false)
				case "tree":
					got, nativeErr = Tree(t.Context(), root, path, 3, 100)
				case "grep":
					args = []string{"grep", "MARK", path}
					var result TextResult
					result, nativeErr = Grep(t.Context(), root, "MARK", GrepOptions{TextTargets: TextTargets{Paths: []string{path}, Limit: 1000}})
					got = result.Output
				case "sed":
					args = []string{"sed", "--fixed", "MARK", "CHANGED", path, "--preview"}
					var result TextResult
					result, nativeErr = Sed(t.Context(), root, "MARK", "CHANGED", SedOptions{TextTargets: TextTargets{Paths: []string{path}, Limit: 1000}, Fixed: true})
					got = result.Output
				}
				cmd := exec.CommandContext(t.Context(), binary, args...)
				cmd.Dir, cmd.Env = root, referenceAgentToolsEnv(t)
				want, refErr := cmd.Output()
				if (nativeErr != nil) != (refErr != nil) {
					t.Fatalf("native error=%v reference error=%v native=%q reference=%q", nativeErr, refErr, got, want)
				}
				if nativeErr == nil && got != string(want) {
					t.Fatalf("native=%q reference=%q", got, want)
				}
			})
		}
	}
}

func TestSummaryPreservesSelectedPath(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "branch", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "branch", "README.md"), []byte("target\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "root.txt"), []byte("root\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("branch", "nested"), filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	raw := root + string(os.PathSeparator) + "alias/.."
	if _, err := os.ReadDir(raw); err != nil {
		t.Fatal(err)
	}
	target := "."
	if _, err := os.Stat(raw + string(os.PathSeparator) + "README.md"); err == nil {
		target = "branch"
	}
	want, err := Summary(context.Background(), root, target)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Summary(context.Background(), root, "alias/..")
	if err != nil || got != want || !strings.Contains(got, "README.md") {
		t.Fatalf("got=%q err=%v want=%q", got, err, want)
	}
}

func TestSedWritePathReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	native, reference := t.TempDir(), t.TempDir()
	for _, root := range []string{native, reference} {
		if err := os.MkdirAll(filepath.Join(root, "branch", "nested"), 0700); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"file.txt": "MARK root\n", "branch/file.txt": "MARK branch\n"} {
			if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(filepath.Join("branch", "nested"), filepath.Join(root, "alias")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
	}
	path := "alias/../file.txt"
	cmd := exec.CommandContext(t.Context(), binary, "sed", "--fixed", "MARK", "CHANGED", path, "--write")
	cmd.Dir, cmd.Env = reference, referenceAgentToolsEnv(t)
	want, refErr := cmd.Output()
	got, err := Sed(t.Context(), native, "MARK", "CHANGED", SedOptions{TextTargets: TextTargets{Paths: []string{path}, Limit: 1000}, Fixed: true, Write: true})
	if refErr != nil || err != nil || got.Output != string(want) {
		t.Fatalf("native=%+v err=%v reference=%q err=%v", got, err, want, refErr)
	}
	for _, name := range []string{"file.txt", "branch/file.txt"} {
		a, err := os.ReadFile(filepath.Join(native, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(reference, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if string(a) != string(b) {
			t.Fatalf("%s native=%q reference=%q", name, a, b)
		}
	}
}
