package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWindowsResolvedPathMatchesFilesystem(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"file.txt", "branch/file.txt"} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	long := filepath.Join(root, strings.Repeat("long", 50), strings.Repeat("nested", 20), "file.txt")
	if err := os.MkdirAll(filepath.Dir(long), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(long, []byte("long"), 0600); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(root, "file.txt"), long}
	if len(filepath.VolumeName(root)) == 2 {
		paths = append(paths, `\\?\`+filepath.Join(root, "file.txt"))
		paths = append(paths, `\\.\`+filepath.Join(root, "file.txt"))
	}
	if err := os.MkdirAll(filepath.Join(root, "branch", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "branch", "nested"), filepath.Join(root, "alias")); err == nil {
		paths = append(paths, root+`\alias\..\file.txt`)
		if len(filepath.VolumeName(root)) == 2 {
			paths = append(paths, `\\?\`+root+`\alias\..\file.txt`)
		}
	} else {
		t.Logf("symlink cases unavailable: %v", err)
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			actual, actualErr := os.Stat(path)
			resolved, err := resolveFilesystemPath(path)
			if (actualErr != nil) != (err != nil) {
				t.Fatalf("stat=%v resolve=%q err=%v", actualErr, resolved, err)
			}
			if actualErr != nil {
				return
			}
			info, err := os.Stat(resolved)
			if err != nil || !os.SameFile(actual, info) {
				t.Fatalf("resolved=%q err=%v does not identify actual target", resolved, err)
			}
		})
	}
}

func TestWindowsFinalPathKeepsAbsoluteNamespace(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`\\?\C:\dir\file`, `C:\dir\file`},
		{`\\?\UNC\server\share\file`, `\\server\share\file`},
		{`\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\file`, `\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\file`},
	} {
		if got := ordinaryFilesystemPath(tc.input); got != tc.want || !filepath.IsAbs(got) {
			t.Errorf("final path %q became %q, want absolute %q", tc.input, got, tc.want)
		}
	}
}

type nativeDriveResult struct {
	Path, Error                                                       string
	TargetExists                                                      bool
	Read, Grep, Sed, RecursiveGrep, RecursiveSed, List, Tree, Symbols string
	TreeDot, TreeFolderDot, TreeParent                                string
	BareGrep, BareSed                                                 string
}

func TestWindowsDriveNative(t *testing.T) {
	if os.Getenv("AMUX_DRIVE_NATIVE_PROBE") == "1" {
		nativeDriveChild(t)
		return
	}
	selected, other := driveReferenceDirectories(t)
	x, y := filepath.VolumeName(other), filepath.VolumeName(selected)
	active, hidden, stale := filepath.Join(other, "active"), filepath.Join(other, "hidden"), filepath.Join(selected, "stale")
	for _, dir := range []string{active, hidden, stale, filepath.Join(hidden, "folder")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{hidden, selected, filepath.Join(hidden, "folder")} {
		if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("needle\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{hidden, selected} {
		if err := os.WriteFile(filepath.Join(dir, "sample.go"), []byte("package example\nfunc Needle() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{"native-write.txt", "reference-write.txt"} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte("needle\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	env := referenceAgentToolsEnv(t, "GIT_CONFIG_GLOBAL="+filepath.Join(selected, "missing-config"), "AGENT_MEMORY_GATEWAY_AUTO_SYNC=false")
	env = driveReferenceEnv(env, y, stale)
	probe := func(state, operand, mode string) nativeDriveResult {
		t.Helper()
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestWindowsDriveNative$", "-test.timeout=30s")
		cmd.Dir = active
		cmd.Env = append(driveReferenceEnv(env, x, state), "AMUX_DRIVE_NATIVE_PROBE=1", "AMUX_DRIVE_NATIVE_SELECTED="+selected, "AMUX_DRIVE_NATIVE_OPERAND="+operand, "AMUX_DRIVE_NATIVE_MODE="+mode)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("native probe: %v: %s", err, out)
		}
		var result nativeDriveResult
		if err := json.NewDecoder(bytes.NewReader(out)).Decode(&result); err != nil {
			t.Fatalf("native probe decode: %v: %s", err, out)
		}
		return result
	}
	if got := probe("", x+"unused", "path"); got.Error != "" || !strings.EqualFold(got.Path, x+`\unused`) {
		t.Fatalf("absent drive state: %+v", got)
	}
	for _, invalid := range []string{"invalid", y + `\wrong`, x + "relative"} {
		if got := probe(invalid, x+"unused", "path"); got.Error == "" || !got.TargetExists {
			t.Fatalf("malformed drive state %q accepted: %+v", invalid, got)
		}
	}
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set; drive-state checks passed")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, drive, physical, operand string }{
		{"other", x, hidden, x + "sample.txt"},
		{"selected", y, selected, y + "sample.txt"},
		{"other-parent-component", x, hidden, x + `folder\..\sample.txt`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := probe(hidden, tc.operand, "full")
			if got.Error != "" || !strings.EqualFold(filepath.Clean(got.Path), filepath.Join(tc.physical, "sample.txt")) {
				t.Fatalf("native resolution: %+v", got)
			}
			run := func(args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), binary, args...)
				cmd.Dir, cmd.Env = selected, driveReferenceEnv(env, x, hidden)
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Run(); err != nil {
					t.Fatalf("reference %q: %v: %s", args, err, &stderr)
				}
				return stdout.String()
			}
			file := tc.operand
			for _, cmp := range []struct {
				name, got string
				args      []string
			}{
				{"read", got.Read, []string{"read", file}},
				{"grep", got.Grep, []string{"grep", "needle", file}},
				{"sed preview", got.Sed, []string{"sed", "--fixed", "needle", "replacement", file, "--preview"}},
				{"list", got.List, []string{"list", tc.drive}},
				{"tree", got.Tree, []string{"tree", tc.drive, "--depth", "1", "--max-files", "20"}},
				{"symbols", got.Symbols, []string{"symbols", tc.drive + "sample.go"}},
			} {
				if want := run(cmp.args...); cmp.got != want {
					t.Errorf("%s native=%q reference=%q", cmp.name, cmp.got, want)
				}
			}
			if tc.name == "selected" {
				if want := run("tree", tc.drive+".", "--depth", "1", "--max-files", "20"); got.TreeDot != want {
					t.Errorf("selected drive dot tree native=%q reference=%q", got.TreeDot, want)
				}
			}
			if tc.name == "other" {
				folder := x + "folder"
				for _, cmp := range []struct {
					name, got string
					args      []string
				}{
					{"recursive grep", got.RecursiveGrep, []string{"grep", "needle", folder}},
					{"recursive sed", got.RecursiveSed, []string{"sed", "--fixed", "needle", "replacement", folder, "--preview"}},
				} {
					if want := run(cmp.args...); cmp.got != want {
						t.Errorf("%s native=%q reference=%q", cmp.name, cmp.got, want)
					}
				}
				for _, cmp := range []struct {
					name, got string
					args      []string
				}{
					{"bare grep", got.BareGrep, []string{"grep", "needle", x}},
					{"bare sed", got.BareSed, []string{"sed", "--fixed", "needle", "replacement", x, "--preview"}},
				} {
					if want := run(cmp.args...); cmp.got != want {
						t.Errorf("%s native=%q reference=%q", cmp.name, cmp.got, want)
					}
				}
				for _, cmp := range []struct{ name, got, path string }{
					{"drive dot", got.TreeDot, x + "."},
					{"folder dot", got.TreeFolderDot, x + `folder\.`},
					{"folder parent", got.TreeParent, x + `folder\..`},
				} {
					if want := run("tree", cmp.path, "--depth", "1", "--max-files", "20"); cmp.got != want {
						t.Errorf("%s tree native=%q reference=%q", cmp.name, cmp.got, want)
					}
				}
			}
			if tc.name == "other-parent-component" {
				return
			}
			mutations := probe(hidden, file, "mutations")
			if mutations.Error != "" {
				t.Fatalf("native filesystem operations: %s", mutations.Error)
			}
			run("cp", file, tc.drive+"reference-copy.txt")
			run("mv", tc.drive+"reference-copy.txt", tc.drive+"reference-moved.txt")
			run("mkdir", tc.drive+"reference-dir")
			run("rm", tc.drive+"reference-moved.txt")
			run("sed", "--fixed", "needle", "replacement", tc.drive+"reference-write.txt", "--write")
			for _, name := range []string{"native-write.txt", "reference-write.txt"} {
				if contents, err := os.ReadFile(filepath.Join(tc.physical, name)); err != nil || string(contents) != "replacement\n" {
					t.Fatalf("rewritten file %s: %q %v", name, contents, err)
				}
			}
			for _, name := range []string{"native-dir", "reference-dir"} {
				if info, err := os.Stat(filepath.Join(tc.physical, name)); err != nil || !info.IsDir() {
					t.Fatalf("created directory %s: %v", name, err)
				}
			}
			for _, name := range []string{"native-copy.txt", "native-moved.txt", "reference-copy.txt", "reference-moved.txt"} {
				if _, err := os.Stat(filepath.Join(tc.physical, name)); !os.IsNotExist(err) {
					t.Fatalf("removed path %s: %v", name, err)
				}
			}
		})
	}
}

func nativeDriveChild(t *testing.T) {
	directory, operand := os.Getenv("AMUX_DRIVE_NATIVE_SELECTED"), os.Getenv("AMUX_DRIVE_NATIVE_OPERAND")
	result := nativeDriveResult{}
	path, err := checkoutPath(directory, operand)
	result.Path = path
	if err != nil {
		result.Error = err.Error()
		result.TargetExists = CheckoutTargetExists(directory, operand)
	}
	if err == nil && os.Getenv("AMUX_DRIVE_NATIVE_MODE") == "mutations" {
		drive := filepath.VolumeName(operand)
		ctx := t.Context()
		if err = Copy(ctx, directory, operand, drive+"native-copy.txt"); err == nil {
			err = Move(ctx, directory, drive+"native-copy.txt", drive+"native-moved.txt")
		}
		if err == nil {
			err = Mkdir(ctx, directory, drive+"native-dir")
		}
		if err == nil {
			err = Remove(ctx, directory, drive+"native-moved.txt")
		}
		if err == nil {
			_, err = Sed(ctx, directory, "needle", "replacement", SedOptions{TextTargets: TextTargets{Paths: []string{drive + "native-write.txt"}, Limit: 1000}, Fixed: true, Write: true})
		}
		if err != nil {
			result.Error = err.Error()
		}
	}
	if err == nil && os.Getenv("AMUX_DRIVE_NATIVE_MODE") == "full" {
		ctx := t.Context()
		drive := filepath.VolumeName(operand)
		result.Read, err = Read(ctx, directory, operand, "")
		if err == nil {
			var r TextResult
			r, err = Grep(ctx, directory, "needle", GrepOptions{TextTargets: TextTargets{Paths: []string{operand}, Limit: 1000}})
			result.Grep = r.Output
		}
		if err == nil {
			var r TextResult
			r, err = Sed(ctx, directory, "needle", "replacement", SedOptions{TextTargets: TextTargets{Paths: []string{operand}, Limit: 1000}, Fixed: true})
			result.Sed = r.Output
		}
		if err == nil {
			result.List, err = List(ctx, directory, drive, false, false)
		}
		if err == nil {
			result.Tree, err = Tree(ctx, directory, drive, 1, 20)
		}
		if err == nil {
			result.Symbols, err = Symbols(ctx, directory, drive+"sample.go", "")
		}
		if err == nil {
			result.TreeDot, err = Tree(ctx, directory, drive+".", 1, 20)
		}
		if err == nil {
			folder := drive + "folder"
			if _, statErr := os.Stat(filepath.Join(filepath.Dir(path), "folder")); statErr == nil {
				var r TextResult
				r, err = Grep(ctx, directory, "needle", GrepOptions{TextTargets: TextTargets{Paths: []string{folder}, Limit: 1000}})
				result.RecursiveGrep = r.Output
				if err == nil {
					r, err = Sed(ctx, directory, "needle", "replacement", SedOptions{TextTargets: TextTargets{Paths: []string{folder}, Limit: 1000}, Fixed: true})
					result.RecursiveSed = r.Output
				}
				if err == nil {
					result.TreeFolderDot, err = Tree(ctx, directory, drive+`folder\.`, 1, 20)
				}
				if err == nil {
					result.TreeParent, err = Tree(ctx, directory, drive+`folder\..`, 1, 20)
				}
				if err == nil {
					r, err = Grep(ctx, directory, "needle", GrepOptions{TextTargets: TextTargets{Paths: []string{drive}, Limit: 1000}})
					result.BareGrep = r.Output
				}
				if err == nil {
					r, err = Sed(ctx, directory, "needle", "replacement", SedOptions{TextTargets: TextTargets{Paths: []string{drive}, Limit: 1000}, Fixed: true})
					result.BareSed = r.Output
				}
			}
		}
		if err != nil {
			result.Error = err.Error()
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		t.Fatal(fmt.Errorf("encode native drive probe: %w", err))
	}
}

type driveReferenceResult struct {
	Parent string `json:"parent"`
	Child  string `json:"child"`
}

// TestWindowsDriveReference runs only the pinned executable and Win32 path
// resolution. It intentionally does not exercise the native implementation.
func TestWindowsDriveReference(t *testing.T) {
	switch os.Getenv("AMUX_DRIVE_CONTRACT_STAGE") {
	case "parent":
		driveReferenceParent(t)
		return
	case "child":
		value, err := filepath.Abs(os.Getenv("AMUX_DRIVE_CONTRACT_OPERAND"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(driveReferenceResult{Child: value}); err != nil {
			t.Fatal(err)
		}
		return
	}

	selected, other := driveReferenceDirectories(t)
	x := filepath.VolumeName(other)
	y := filepath.VolumeName(selected)
	active := filepath.Join(other, "active")
	hidden := filepath.Join(other, "hidden")
	inactiveSelected := filepath.Join(selected, "inactive")
	for _, dir := range []string{active, hidden, inactiveSelected} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	const filename = "sample.txt"
	const content = "needle\n"
	for _, dir := range []string{hidden, selected} {
		if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	baseEnv := referenceAgentToolsEnv(t,
		"GIT_CONFIG_GLOBAL="+filepath.Join(selected, "no-git-config"),
		"CODEX_HOME="+filepath.Join(selected, "codex"),
		"AGENT_MEMORY_GATEWAY_AUTO_SYNC=false",
	)
	// Even an explicit stale entry for the selected drive must lose to the
	// child's current directory. The other drive's entry remains authoritative.
	baseEnv = driveReferenceEnv(baseEnv, y, inactiveSelected)
	operand := x + filename
	for _, tc := range []struct {
		name, state, operand, want string
	}{
		{"other-drive-present", hidden, operand, filepath.Join(hidden, filename)},
		{"other-drive-absent", "", operand, x + `\` + filename},
		{"selected-drive", hidden, y + filename, filepath.Join(selected, filename)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := driveReferenceProbe(t, baseEnv, active, selected, x, tc.state, tc.operand)
			if !strings.EqualFold(result.Child, tc.want) {
				t.Fatalf("child GetFullPathName(%q)=%q, want %q", tc.operand, result.Child, tc.want)
			}
			if tc.name == "other-drive-present" && (!strings.EqualFold(result.Parent, filepath.Join(active, filename)) || strings.EqualFold(result.Parent, result.Child)) {
				t.Fatalf("parent active drive=%q and child hidden drive=%q do not demonstrate distinct bases", result.Parent, result.Child)
			}
			if tc.name == "selected-drive" && !strings.EqualFold(result.Parent, filepath.Join(inactiveSelected, filename)) {
				t.Fatalf("parent did not observe the selected drive's controlled inactive entry: %q", result.Parent)
			}
		})
	}
	// Malformed entries are observational only: their behavior is not used as
	// a contract for native code or as authorization to pick a fallback.
	t.Run("malformed-state-observation", func(t *testing.T) {
		result, err := driveReferenceRunProbe(t.Context(), baseEnv, active, selected, x, "not-an-absolute-drive-path", operand)
		if err != nil {
			t.Logf("malformed state rejected by child startup or path resolution: %v", err)
		} else {
			t.Logf("malformed state child resolution: %q", result.Child)
		}
	})

	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set; Win32 drive-state checks passed")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	env := driveReferenceEnv(baseEnv, x, hidden)
	for _, tc := range []struct{ name, operand string }{{"other-drive", operand}, {"selected-drive", y + filename}} {
		t.Run("pinned-"+tc.name, func(t *testing.T) {
			run := func(args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), binary, args...)
				cmd.Dir, cmd.Env = selected, env
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Run(); err != nil {
					t.Fatalf("reference %q: %v; stderr=%q", args, err, stderr.String())
				}
				return stdout.String()
			}
			if got := run("read", tc.operand); got != content {
				t.Fatalf("read %q = %q, want %q", tc.operand, got, content)
			}
			display := filepath.ToSlash(tc.operand)
			if got := run("grep", "needle", tc.operand); !strings.Contains(got, "match: "+display+":1:1: needle") {
				t.Fatalf("grep must preserve operand spelling %q: %q", display, got)
			}
			hash := fnv.New64a()
			_, _ = hash.Write([]byte(display))
			want := fmt.Sprintf("preview: r:%016x:1:1:1 %s:1:1 needle => replacement", hash.Sum64(), display)
			if got := run("sed", "--fixed", "needle", "replacement", tc.operand, "--preview"); !strings.Contains(got, want) {
				t.Fatalf("sed must preserve operand spelling and preview id %q: %q", want, got)
			}
		})
	}
}

func driveReferenceParent(t *testing.T) {
	operand := os.Getenv("AMUX_DRIVE_CONTRACT_OPERAND")
	parent, err := filepath.Abs(operand)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), executable, "-test.run=^TestWindowsDriveReference$", "-test.timeout=30s")
	child.Dir = os.Getenv("AMUX_DRIVE_CONTRACT_SELECTED")
	child.Env = append(os.Environ(), "AMUX_DRIVE_CONTRACT_STAGE=child")
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("nested child: %v: %s", err, out)
	}
	var result driveReferenceResult
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&result); err != nil {
		t.Fatalf("decode nested child: %v: %s", err, out)
	}
	result.Parent = parent
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		t.Fatal(err)
	}
}

func driveReferenceProbe(t *testing.T, env []string, active, selected, drive, state, operand string) driveReferenceResult {
	t.Helper()
	result, err := driveReferenceRunProbe(t.Context(), env, active, selected, drive, state, operand)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func driveReferenceRunProbe(ctx context.Context, env []string, active, selected, drive, state, operand string) (driveReferenceResult, error) {
	var result driveReferenceResult
	executable, err := os.Executable()
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestWindowsDriveReference$", "-test.timeout=30s")
	cmd.Dir = active
	cmd.Env = append(driveReferenceEnv(env, drive, state), "AMUX_DRIVE_CONTRACT_STAGE=parent", "AMUX_DRIVE_CONTRACT_SELECTED="+selected, "AMUX_DRIVE_CONTRACT_OPERAND="+operand)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return result, fmt.Errorf("parent probe: %w: %s", err, out)
	}
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&result); err != nil {
		return result, fmt.Errorf("decode parent probe: %w: %s", err, out)
	}
	return result, nil
}

func driveReferenceEnv(env []string, drive, state string) []string {
	prefix := "=" + drive + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if len(entry) >= len(prefix) && strings.EqualFold(entry[:len(prefix)], prefix) {
			continue
		}
		out = append(out, entry)
	}
	if state != "" {
		out = append(out, prefix+state)
	}
	return out
}

func driveReferenceDirectories(t *testing.T) (string, string) {
	t.Helper()
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := working
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatal("repository root not found")
		}
		root = parent
	}
	selectedDrive := filepath.VolumeName(root)
	if len(selectedDrive) != 2 || selectedDrive[1] != ':' {
		t.Skip("repository is not on a drive-letter volume")
	}
	candidates := []string{os.TempDir(), filepath.Join(os.Getenv("LOCALAPPDATA"), "Temp"), filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local", "Temp")}
	for _, base := range candidates {
		otherDrive := filepath.VolumeName(base)
		if len(otherDrive) != 2 || strings.EqualFold(otherDrive, selectedDrive) {
			continue
		}
		if info, err := os.Stat(base); err != nil || !info.IsDir() {
			continue
		}
		other, err := os.MkdirTemp(base, "amux-drive-reference-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(other) })
		target := filepath.Join(root, "target")
		if err := os.MkdirAll(target, 0700); err != nil {
			t.Fatal(err)
		}
		selected, err := os.MkdirTemp(target, "drive-reference-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(selected) })
		return selected, other
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal("hosted Windows contract check requires two writable drive-letter filesystems")
	}
	t.Skip("two writable drive-letter filesystems are unavailable")
	return "", ""
}

func TestDriveRelativeBaseFromEnvironment(t *testing.T) {
	for _, volume := range []string{"1:", "::", "X", "\\\\server\\share"} {
		if _, err := driveRelativeBase(volume, nil); err == nil {
			t.Fatalf("invalid drive volume %q accepted", volume)
		}
	}
	for _, tc := range []struct {
		name string
		env  []string
		want string
		bad  bool
	}{
		{"absent", nil, `X:\`, false},
		{"valid", []string{`=x:=X:\one\..\target`}, `X:\one\..\target`, false},
		{"last wins", []string{`=X:=X:\first`, `=x:=X:\last`}, `X:\last`, false},
		{"empty", []string{`=X:=`}, "", true},
		{"missing separator", []string{`=X:`}, "", true},
		{"invalid separator", []string{`=X:broken`}, "", true},
		{"relative", []string{`=X:=X:relative`}, "", true},
		{"other drive", []string{`=X:=Y:\wrong`}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := driveRelativeBase("X:", tc.env)
			if (err != nil) != tc.bad || !strings.EqualFold(got, tc.want) {
				t.Fatalf("base=%q err=%v, want %q bad=%v", got, err, tc.want, tc.bad)
			}
		})
	}
}

func TestCheckoutPathWindowsRootsAndDrives(t *testing.T) {
	directory := t.TempDir()
	volume := filepath.VolumeName(directory)
	if len(volume) != 2 || volume[1] != ':' {
		t.Skip("fixture is not on a drive-letter volume")
	}
	if err := os.Mkdir(filepath.Join(directory, "relative"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "file"), []byte("selected checkout"), 0600); err != nil {
		t.Fatal(err)
	}
	rooted, err := checkoutPath(directory, `\rooted\..\file`)
	if err != nil || rooted != volume+`\rooted\..\file` {
		t.Fatalf("rooted=%q err=%v", rooted, err)
	}
	relative, err := checkoutPath(directory, volume+`relative\..\file`)
	if err != nil || !strings.HasSuffix(relative, `\relative\..\file`) {
		t.Fatalf("drive relative=%q err=%v", relative, err)
	}
	actual, err := os.Stat(relative)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := os.Stat(filepath.Join(directory, "file"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(actual, expected) {
		t.Fatalf("drive relative=%q does not select directory %q", relative, directory)
	}
	other := "Z:"
	if strings.EqualFold(volume, other) {
		other = "Y:"
	}
	base, err := driveRelativeBase(other, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	got, err := checkoutPath(directory, other+`relative`)
	if err != nil || !strings.EqualFold(got, filepath.Join(base, "relative")) {
		t.Fatalf("different drive path = %q, error = %v", got, err)
	}
}
