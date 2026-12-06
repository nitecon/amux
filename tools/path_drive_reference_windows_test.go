//go:build windows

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
