package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEmptyMutationPathsPreserveCheckout(t *testing.T) {
	for name, operation := range map[string]func(context.Context, string) error{
		"copy source":      func(ctx context.Context, dir string) error { return Copy(ctx, dir, "", "copy") },
		"copy destination": func(ctx context.Context, dir string) error { return Copy(ctx, dir, "source", "") },
		"move source":      func(ctx context.Context, dir string) error { return Move(ctx, dir, "", "moved") },
		"move destination": func(ctx context.Context, dir string) error { return Move(ctx, dir, "source", "") },
		"mkdir":            func(ctx context.Context, dir string) error { return Mkdir(ctx, dir, "") },
		"remove":           func(ctx context.Context, dir string) error { return Remove(ctx, dir, "") },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "source", "preserved")
			if err := operation(t.Context(), dir); err == nil {
				t.Error("empty mutation path was accepted")
			}
			assertFile(t, dir, "source", "preserved")
		})
	}
}

func TestCopyProtectsSourceAliases(t *testing.T) {
	for _, name := range []string{"same", "hardlink", "symlink"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "source", "preserve me")
			destination := "source"
			switch name {
			case "hardlink":
				destination = "alias"
				if err := os.Link(filepath.Join(dir, "source"), filepath.Join(dir, destination)); err != nil {
					t.Skipf("hardlink unavailable: %v", err)
				}
			case "symlink":
				destination = "alias"
				if err := os.Symlink("source", filepath.Join(dir, destination)); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			if err := Copy(context.Background(), dir, "source", destination); err == nil {
				t.Fatal("copy of same file succeeded")
			}
			assertFile(t, dir, "source", "preserve me")
		})
	}
}

func TestDirectoryCopyRejectsDescendantsAndCycles(t *testing.T) {
	for _, operation := range []string{"copy", "move"} {
		for _, alias := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/alias=%t", operation, alias), func(t *testing.T) {
				dir := t.TempDir()
				writeFixture(t, dir, "source/file", "keep")
				destination := "source/new/child"
				if alias {
					if err := os.Symlink("source", filepath.Join(dir, "alias")); err != nil {
						t.Skipf("symlink unavailable: %v", err)
					}
					destination = "alias/new/child"
				}
				var err error
				if operation == "copy" {
					err = Copy(context.Background(), dir, "source", destination)
				} else {
					err = Move(context.Background(), dir, "source", destination)
				}
				if err == nil {
					t.Fatal("directory into descendant succeeded")
				}
				assertFile(t, dir, "source/file", "keep")
				if _, err := os.Lstat(filepath.Join(dir, "source", "new")); !os.IsNotExist(err) {
					t.Fatalf("destination created: %v", err)
				}
			})
		}
	}
	t.Run("recursive symlink", func(t *testing.T) {
		dir := t.TempDir()
		writeFixture(t, dir, "source/file", "keep")
		if err := os.Symlink(".", filepath.Join(dir, "source", "cycle")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if err := Copy(context.Background(), dir, "source", "destination"); err == nil {
			t.Fatal("symlink cycle succeeded")
		}
		assertFile(t, dir, "source/file", "keep")
	})
	t.Run("move directory to itself", func(t *testing.T) {
		dir := t.TempDir()
		writeFixture(t, dir, "source/file", "keep")
		if err := Move(context.Background(), dir, "source", "source"); err != nil {
			t.Fatal(err)
		}
		assertFile(t, dir, "source/file", "keep")
	})
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

type cancelWriter struct{ cancel context.CancelFunc }

func (w cancelWriter) Write(p []byte) (int, error) { w.cancel(); return len(p), nil }

func TestCopyWithContextErrors(t *testing.T) {
	if _, err := copyWithContext(context.Background(), io.Discard, failingReader{}); err == nil || err.Error() != "read failed" {
		t.Fatalf("read error: %v", err)
	}
	if _, err := copyWithContext(context.Background(), failingWriter{}, strings.NewReader("data")); err == nil || err.Error() != "write failed" {
		t.Fatalf("write error: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := copyWithContext(ctx, cancelWriter{cancel}, strings.NewReader(strings.Repeat("x", 65536))); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel error: %v", err)
	}
}

func TestFileMutations(t *testing.T) {
	t.Run("copy file creates parents and replaces destination", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "source.txt", "new")
		writeFixture(t, directory, "nested/dest.txt", "old")
		if err := Copy(context.Background(), directory, "source.txt", "nested/dest.txt"); err != nil {
			t.Fatal(err)
		}
		assertFile(t, directory, "nested/dest.txt", "new")
		assertFile(t, directory, "source.txt", "new")
	})

	t.Run("copy directory recursively merges", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "source/child/file.txt", "copied")
		writeFixture(t, directory, "destination/kept.txt", "kept")
		if err := Copy(context.Background(), directory, "source", "destination"); err != nil {
			t.Fatal(err)
		}
		assertFile(t, directory, "destination/child/file.txt", "copied")
		assertFile(t, directory, "destination/kept.txt", "kept")
	})

	t.Run("copy over directory destination fails", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "source.txt", "source")
		if err := os.Mkdir(filepath.Join(directory, "destination"), 0700); err != nil {
			t.Fatal(err)
		}
		err := Copy(context.Background(), directory, "source.txt", "destination")
		if err == nil || !strings.Contains(err.Error(), "Failed to copy source.txt to destination") {
			t.Fatalf("copy file to directory error = %v", err)
		}
	})

	t.Run("copy directory over file fails", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "source/file.txt", "source")
		writeFixture(t, directory, "destination", "file")
		err := Copy(context.Background(), directory, "source", "destination")
		if err == nil || !strings.Contains(err.Error(), "Failed to create directory destination") {
			t.Fatalf("copy directory to file error = %v", err)
		}
	})

	t.Run("copy missing source reports error after making destination parents", func(t *testing.T) {
		directory := t.TempDir()
		err := Copy(context.Background(), directory, "missing", "created/parent/output")
		if err == nil || !strings.Contains(err.Error(), "Failed to copy missing to created/parent/output") {
			t.Fatalf("copy missing error = %v", err)
		}
		if info, err := os.Stat(filepath.Join(directory, "created/parent")); err != nil || !info.IsDir() {
			t.Fatalf("destination parent side effect = %v, %v", info, err)
		}
	})

	t.Run("move creates parents", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "source.txt", "moved")
		if err := Move(context.Background(), directory, "source.txt", "nested/dest.txt"); err != nil {
			t.Fatal(err)
		}
		assertFile(t, directory, "nested/dest.txt", "moved")
		if _, err := os.Lstat(filepath.Join(directory, "source.txt")); !os.IsNotExist(err) {
			t.Fatalf("source remains after move: %v", err)
		}
	})

	t.Run("move falls back to merge when destination directory is nonempty", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "source/copied.txt", "source")
		writeFixture(t, directory, "destination/kept.txt", "kept")
		if err := Move(context.Background(), directory, "source", "destination"); err != nil {
			t.Fatal(err)
		}
		assertFile(t, directory, "destination/copied.txt", "source")
		assertFile(t, directory, "destination/kept.txt", "kept")
		if _, err := os.Lstat(filepath.Join(directory, "source")); !os.IsNotExist(err) {
			t.Fatalf("source remains after fallback move: %v", err)
		}
	})

	t.Run("mkdir creates parents and accepts existing directory", func(t *testing.T) {
		directory := t.TempDir()
		for range 2 {
			if err := Mkdir(context.Background(), directory, "nested/path"); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("mkdir existing file fails", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "file", "content")
		err := Mkdir(context.Background(), directory, "file")
		if err == nil || !strings.Contains(err.Error(), "Failed to create directory file") {
			t.Fatalf("mkdir file error = %v", err)
		}
	})

	t.Run("remove file and directory", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "file", "content")
		writeFixture(t, directory, "nested/file", "content")
		if err := Remove(context.Background(), directory, "file"); err != nil {
			t.Fatal(err)
		}
		if err := Remove(context.Background(), directory, "nested"); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"file", "nested"} {
			if _, err := os.Lstat(filepath.Join(directory, name)); !os.IsNotExist(err) {
				t.Errorf("%s remains: %v", name, err)
			}
		}
	})

	t.Run("remove dangling symlink and directory symlink without following", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "target/file", "keep")
		if err := os.Symlink("absent", filepath.Join(directory, "dangling")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if err := os.Symlink("target", filepath.Join(directory, "target-link")); err != nil {
			t.Skipf("directory symlink unavailable: %v", err)
		}
		if err := Remove(context.Background(), directory, "dangling"); err != nil {
			t.Fatal(err)
		}
		if err := Remove(context.Background(), directory, "target-link"); err != nil {
			t.Fatal(err)
		}
		assertFile(t, directory, "target/file", "keep")
	})

	t.Run("copy symlink copies target contents", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "target/file", "target")
		if err := os.Symlink("target/file", filepath.Join(directory, "link")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if err := Copy(context.Background(), directory, "link", "copy"); err != nil {
			t.Fatal(err)
		}
		assertFile(t, directory, "copy", "target")
		info, err := os.Lstat(filepath.Join(directory, "copy"))
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("copy preserved symlink instead of target file: %v, %v", info, err)
		}
	})

	t.Run("copy and move require live context", func(t *testing.T) {
		directory := t.TempDir()
		writeFixture(t, directory, "source", "content")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := Copy(ctx, directory, "source", "copy"); err != context.Canceled {
			t.Fatalf("canceled copy error = %v", err)
		}
		if err := Move(ctx, directory, "source", "moved"); err != context.Canceled {
			t.Fatalf("canceled move error = %v", err)
		}
		assertFile(t, directory, "source", "content")
	})
}

// Set AMUX_REFERENCE_AGENT_TOOLS to the pinned v2.0.0 binary to run actual
// operation parity in disposable, separately initialized directories.
func TestFileMutationsReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	env := referenceAgentToolsEnv(t)
	version := exec.Command(binary, "--version")
	version.Env = env
	if output, err := version.CombinedOutput(); err != nil || strings.TrimSpace(string(output)) != "agent-tools 2.0.0" {
		t.Fatalf("reference version %q: %v", output, err)
	}
	tests := []struct {
		name  string
		args  []string
		setup func(*testing.T, string)
		run   func(context.Context, string) error
	}{
		{
			name:  "copy file",
			args:  []string{"cp", "source", "nested/destination"},
			setup: func(t *testing.T, dir string) { writeFixture(t, dir, "source", "copy") },
			run:   func(ctx context.Context, dir string) error { return Copy(ctx, dir, "source", "nested/destination") },
		},
		{
			name: "copy directory merge",
			args: []string{"cp", "source", "destination"},
			setup: func(t *testing.T, dir string) {
				writeFixture(t, dir, "source/child/file", "copy")
				writeFixture(t, dir, "destination/kept", "keep")
			},
			run: func(ctx context.Context, dir string) error { return Copy(ctx, dir, "source", "destination") },
		},
		{
			name: "copy directory symlink follows target",
			args: []string{"cp", "link", "destination"},
			setup: func(t *testing.T, dir string) {
				writeFixture(t, dir, "target/file", "copy")
				if err := os.Symlink("target", filepath.Join(dir, "link")); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			},
			run: func(ctx context.Context, dir string) error { return Copy(ctx, dir, "link", "destination") },
		},
		{
			name:  "copy missing source error",
			args:  []string{"cp", "missing", "nested/destination"},
			setup: func(*testing.T, string) {},
			run:   func(ctx context.Context, dir string) error { return Copy(ctx, dir, "missing", "nested/destination") },
		},
		{
			name: "copy file to directory error",
			args: []string{"cp", "source", "destination"},
			setup: func(t *testing.T, dir string) {
				writeFixture(t, dir, "source", "copy")
				if err := os.Mkdir(filepath.Join(dir, "destination"), 0700); err != nil {
					t.Fatal(err)
				}
			},
			run: func(ctx context.Context, dir string) error { return Copy(ctx, dir, "source", "destination") },
		},
		{
			name:  "move file",
			args:  []string{"mv", "source", "nested/destination"},
			setup: func(t *testing.T, dir string) { writeFixture(t, dir, "source", "move") },
			run:   func(ctx context.Context, dir string) error { return Move(ctx, dir, "source", "nested/destination") },
		},
		{
			name: "move directory fallback merge",
			args: []string{"mv", "source", "destination"},
			setup: func(t *testing.T, dir string) {
				writeFixture(t, dir, "source/copied", "copy")
				writeFixture(t, dir, "destination/kept", "keep")
			},
			run: func(ctx context.Context, dir string) error { return Move(ctx, dir, "source", "destination") },
		},
		{
			name:  "mkdir nested",
			args:  []string{"mkdir", "nested/path"},
			setup: func(*testing.T, string) {},
			run:   func(ctx context.Context, dir string) error { return Mkdir(ctx, dir, "nested/path") },
		},
		{
			name:  "mkdir file conflict",
			args:  []string{"mkdir", "file"},
			setup: func(t *testing.T, dir string) { writeFixture(t, dir, "file", "x") },
			run:   func(ctx context.Context, dir string) error { return Mkdir(ctx, dir, "file") },
		},
		{
			name:  "remove file",
			args:  []string{"rm", "file"},
			setup: func(t *testing.T, dir string) { writeFixture(t, dir, "file", "x") },
			run:   func(ctx context.Context, dir string) error { return Remove(ctx, dir, "file") },
		},
		{
			name:  "remove directory",
			args:  []string{"rm", "nested"},
			setup: func(t *testing.T, dir string) { writeFixture(t, dir, "nested/file", "x") },
			run:   func(ctx context.Context, dir string) error { return Remove(ctx, dir, "nested") },
		},
		{
			name: "remove directory symlink without following",
			args: []string{"rm", "link"},
			setup: func(t *testing.T, dir string) {
				writeFixture(t, dir, "target/file", "keep")
				if err := os.Symlink("target", filepath.Join(dir, "link")); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			},
			run: func(ctx context.Context, dir string) error { return Remove(ctx, dir, "link") },
		},
		{
			name:  "remove missing error",
			args:  []string{"rm", "missing"},
			setup: func(*testing.T, string) {},
			run:   func(ctx context.Context, dir string) error { return Remove(ctx, dir, "missing") },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			referenceDir, nativeDir := t.TempDir(), t.TempDir()
			tt.setup(t, referenceDir)
			tt.setup(t, nativeDir)
			command := exec.Command(binary, tt.args...)
			command.Dir = referenceDir
			command.Env = env
			referenceOutput, referenceErr := command.CombinedOutput()
			nativeErr := tt.run(context.Background(), nativeDir)
			if (referenceErr != nil) != (nativeErr != nil) {
				t.Fatalf("error mismatch: native=%v reference=%v (%s)", nativeErr, referenceErr, referenceOutput)
			}
			if nativeErr != nil && nativeErr.Error() != string(referenceOutput) {
				t.Fatalf("native error %q != reference output %q", nativeErr, referenceOutput)
			}
			referenceState := mutationSnapshot(t, referenceDir)
			nativeState := mutationSnapshot(t, nativeDir)
			if !reflect.DeepEqual(nativeState, referenceState) {
				t.Fatalf("state mismatch:\nnative:    %#v\nreference: %#v", nativeState, referenceState)
			}
		})
	}
}

func writeFixture(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func assertFile(t *testing.T, root, name, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}

func mutationSnapshot(t *testing.T, root string) []string {
	t.Helper()
	var state []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if relative == "." {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			state = append(state, "link "+filepath.ToSlash(relative)+" -> "+target)
		case info.IsDir():
			state = append(state, "dir "+filepath.ToSlash(relative))
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			state = append(state, "file "+filepath.ToSlash(relative)+" "+string(data)+" "+info.Mode().Perm().String())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}
