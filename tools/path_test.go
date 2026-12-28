package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestRebasedPathsPinnedParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	fixture := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		for name, body := range map[string]string{"doc.md": "# Root\nroot content\n", "branch/doc.md": "# Target\n## Section\nbranch content\n", "branch/dir/item.txt": "inside\n"} {
			path := filepath.Join(root, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(filepath.Join(root, "branch", "nested"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("branch", "nested"), filepath.Join(root, "alias")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		return root
	}
	cases := []struct {
		name   string
		args   []string
		native func(context.Context, string) (string, error)
	}{
		{"read through symlink parent", []string{"read", "alias/../doc.md"}, func(ctx context.Context, root string) (string, error) { return Read(ctx, root, "alias/../doc.md", "") }},
		{"outline through symlink parent", []string{"doc", "outline", "alias/../doc.md"}, func(ctx context.Context, root string) (string, error) { return Outline(ctx, root, "alias/../doc.md") }},
		{"section through symlink parent", []string{"doc", "section", "alias/../doc.md", "Section"}, func(ctx context.Context, root string) (string, error) {
			return Section(ctx, root, "alias/../doc.md", "Section")
		}},
		{"missing intermediate", []string{"read", "missing/../doc.md"}, func(ctx context.Context, root string) (string, error) {
			return Read(ctx, root, "missing/../doc.md", "")
		}},
		{"copy file", []string{"cp", "alias/../doc.md", "copy.md"}, func(ctx context.Context, root string) (string, error) {
			return "", Copy(ctx, root, "alias/../doc.md", "copy.md")
		}},
		{"copy destination parent", []string{"cp", "doc.md", "alias/../created/copy.md"}, func(ctx context.Context, root string) (string, error) {
			return "", Copy(ctx, root, "doc.md", "alias/../created/copy.md")
		}},
		{"move destination parent", []string{"mv", "doc.md", "alias/../created/moved.md"}, func(ctx context.Context, root string) (string, error) {
			return "", Move(ctx, root, "doc.md", "alias/../created/moved.md")
		}},
		{"copy directory", []string{"cp", "alias/../dir", "copied"}, func(ctx context.Context, root string) (string, error) {
			return "", Copy(ctx, root, "alias/../dir", "copied")
		}},
		{"move distinct paths with equal lexical form", []string{"mv", "alias/../doc.md", "doc.md"}, func(ctx context.Context, root string) (string, error) {
			return "", Move(ctx, root, "alias/../doc.md", "doc.md")
		}},
		{"remove file", []string{"rm", "alias/../doc.md"}, func(ctx context.Context, root string) (string, error) {
			return "", Remove(ctx, root, "alias/../doc.md")
		}},
		{"remove directory", []string{"rm", "alias/../dir"}, func(ctx context.Context, root string) (string, error) {
			return "", Remove(ctx, root, "alias/../dir")
		}},
		{"mkdir", []string{"mkdir", "alias/../created/sub"}, func(ctx context.Context, root string) (string, error) {
			return "", Mkdir(ctx, root, "alias/../created/sub")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			native, reference := fixture(t), fixture(t)
			cmd := exec.Command(binary, tc.args...)
			cmd.Dir, cmd.Env = reference, referenceAgentToolsEnv(t)
			want, refErr := cmd.Output()
			got, nativeErr := tc.native(t.Context(), native)
			if (refErr != nil) != (nativeErr != nil) {
				t.Fatalf("native err=%v reference err=%v", nativeErr, refErr)
			}
			if len(tc.args) > 0 && (tc.args[0] == "read" || tc.args[0] == "doc") && refErr == nil && got != string(want) {
				t.Fatalf("native=%q reference=%q", got, want)
			}
			for _, path := range []string{"doc.md", "branch/doc.md", "branch/dir/item.txt", "copy.md", "copied/item.txt", "created/sub", "branch/created/sub", "branch/created/copy.md", "branch/created/moved.md"} {
				a, ae := os.ReadFile(filepath.Join(native, path))
				b, be := os.ReadFile(filepath.Join(reference, path))
				if (ae == nil) != (be == nil) || ae == nil && !reflect.DeepEqual(a, b) {
					t.Fatalf("%s native=%q (%v) reference=%q (%v)", path, a, ae, b, be)
				}
				ai, ae := os.Stat(filepath.Join(native, path))
				bi, be := os.Stat(filepath.Join(reference, path))
				if (ae == nil) != (be == nil) || ae == nil && ai.IsDir() != bi.IsDir() {
					t.Fatalf("%s native stat=%v ref stat=%v", path, ae, be)
				}
			}
		})
	}
}

func TestCheckoutTargetExistsPreservesComponents(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink-parent semantics")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "branch", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "branch", "only.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("branch", "nested"), filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if !CheckoutTargetExists(root, "alias/../only.txt") {
		t.Fatal("symlink parent target not found")
	}
	if CheckoutTargetExists(root, "missing/../alias") {
		t.Fatal("missing intermediate was cleaned away")
	}
}

func TestCopyRejectsMissingDotParentSymlinkIntoSource(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "source"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "source", "file"), []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("source", filepath.Join(root, "source-alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := Copy(t.Context(), root, "source", "missing/./../source-alias/new"); err == nil {
		t.Fatal("recursive destination behind missing dot-parent path accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "source", "new")); !os.IsNotExist(err) {
		t.Fatalf("destination created or unexpected error: %v", err)
	}
}

func TestSourceToolsPathReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "branch", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"code.go":         "package fixture\nfunc Root() {}\n",
		"branch/code.go":  "package fixture\nfunc Target() {}\n",
		"root.md":         "---\ntype: Service\ntitle: Root\n---\nroot\n",
		"branch/index.md": "---\nokf_version: '0.2'\ntype: Index\ntitle: Target\n---\ntarget\n",
	} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("branch", "nested"), filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	for _, tc := range []struct {
		name string
		args []string
		call func() (string, error)
	}{
		{"symbols", []string{"symbols", "alias/../code.go"}, func() (string, error) { return Symbols(t.Context(), root, "alias/../code.go", "") }},
		{"symbol", []string{"symbol", "Target", "--file", "alias/../code.go"}, func() (string, error) { return Symbol(t.Context(), root, "Target", "alias/../code.go", "") }},
		{"bundle", []string{"okf", "validate", "alias/.."}, func() (string, error) { return ValidateKnowledgeBundle(t.Context(), root, "alias/..") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), binary, tc.args...)
			cmd.Dir, cmd.Env = root, referenceAgentToolsEnv(t)
			want, refErr := cmd.Output()
			got, err := tc.call()
			if (refErr != nil) != (err != nil) || err == nil && got != string(want) {
				t.Fatalf("native=%q err=%v reference=%q err=%v", got, err, want, refErr)
			}
		})
	}
}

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
