//go:build windows

package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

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
