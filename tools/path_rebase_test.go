package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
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
