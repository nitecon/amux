package submission

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestPreferencesPathUsesTrimmedOverrideThenEnvironment(t *testing.T) {
	override := filepath.Join(t.TempDir(), "override.json")
	configured := filepath.Join(t.TempDir(), "environment.json")
	tests := []struct {
		name, override, configured, want string
	}{
		{name: "explicit override", override: " " + override + " ", configured: configured, want: override},
		{name: "configured fallback", configured: " " + configured + " ", want: configured},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := PreferencesPath(tt.override, tt.configured)
			if err != nil || got != tt.want {
				t.Errorf("PreferencesPath()\n Recv: %#v, %v\n Want: %#v, nil", got, err, tt.want)
			}
		})
	}
}

func TestOptionalPreferencesPathKeepsExplicitPinsAndAllowsHeadlessDefault(t *testing.T) {
	clearUserConfigEnvironment(t)
	configured := filepath.Join(t.TempDir(), "environment.json")
	override := filepath.Join(t.TempDir(), "override.json")
	tests := []struct {
		name, override, configured, want string
	}{
		{name: "configured fallback", override: " \t ", configured: " " + configured + " ", want: configured},
		{name: "explicit override", override: override, configured: configured, want: override},
		{name: "unconfigured headless client", override: " \t ", configured: " \t "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := OptionalPreferencesPath(tt.override, tt.configured)
			if err != nil || got != tt.want {
				t.Errorf("OptionalPreferencesPath()\n Recv: %#v, %v\n Want: %#v, nil", got, err, tt.want)
			}
		})
	}
}

func clearUserConfigEnvironment(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", "")
		t.Setenv("USERPROFILE", "")
		return
	}
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
}

func TestSharedPreferencesDefaultsNestedFieldsAndPreservesOtherRootData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "work.json")
	if got, err := LoadPreferences(path); err != nil || got != DefaultPreferences() {
		t.Fatalf("missing document = %+v, %v", got, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	original := `{"mode":"client","enrolled":{"node_id":"saved"},"work_submission":{}}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadPreferences(path); err != nil || got != DefaultPreferences() {
		t.Fatalf("omitted nested values = %+v, %v", got, err)
	}
	want := Preferences{Mode: PullRequestMode, BranchPrefix: "review/"}
	if err := SavePreferences(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadPreferences(path)
	if err != nil || got != want {
		t.Fatalf("saved preferences = %+v, %v; want %+v", got, err, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	var enrolled map[string]string
	if string(root["mode"]) != `"client"` || json.Unmarshal(root["enrolled"], &enrolled) != nil || enrolled["node_id"] != "saved" {
		t.Fatalf("unknown root fields were not preserved: %s", data)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("saved file permissions = %v, %v; want 0600", info, err)
		}
	}
}

func TestSharedPreferencesRejectNullCorruptOversizedAndUnknownFieldsWithoutOverwrite(t *testing.T) {
	for name, contents := range map[string]string{
		"nested null":   `{"work_submission":null}`,
		"mode null":     `{"work_submission":{"mode":null}}`,
		"prefix null":   `{"work_submission":{"branch_prefix":null}}`,
		"unknown field": `{"work_submission":{"extra":true}}`,
		"invalid root":  `[]`,
		"trailing":      `{} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "work.json")
			if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadPreferences(path); err == nil {
				t.Fatal("invalid preferences were accepted")
			}
			if err := SavePreferences(path, DefaultPreferences()); err == nil {
				t.Fatal("invalid existing preferences were overwritten")
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != contents {
				t.Fatalf("invalid source changed: %q, %v", data, err)
			}
		})
	}
	large := filepath.Join(t.TempDir(), "large.json")
	if err := os.WriteFile(large, []byte(strings.Repeat("x", maxPreferencesBytes+1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPreferences(large); err == nil || !strings.Contains(err.Error(), "exceed 1 MiB") {
		t.Fatalf("oversized document error = %v", err)
	}
	if err := SavePreferences(large, DefaultPreferences()); err == nil {
		t.Fatal("oversized document was overwritten")
	}
	valid := filepath.Join(t.TempDir(), "valid.json")
	if err := SavePreferences(valid, DefaultPreferences()); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(valid)
	tooLarge := DefaultPreferences()
	tooLarge.BranchPrefix = strings.Repeat("p", maxPreferencesBytes)
	if err := SavePreferences(valid, tooLarge); err == nil {
		t.Fatal("oversized write was accepted")
	}
	after, _ := os.ReadFile(valid)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("oversized write changed the existing preferences")
	}
}

const processWriterEnv = "AMUX_TEST_PREFERENCES_WRITER"

// TestPreferencesProcessWriter is the child body for the cross-process test.
// It is a no-op unless launched by that test.
func TestPreferencesProcessWriter(t *testing.T) {
	role := os.Getenv(processWriterEnv)
	if role == "" {
		t.Skip("child process helper")
	}
	path := os.Getenv("AMUX_TEST_PREFERENCES_PATH")
	count, _ := strconv.Atoi(os.Getenv("AMUX_TEST_PREFERENCES_COUNT"))
	for i := range count {
		var err error
		if role == "save" {
			err = SavePreferences(path, Preferences{Mode: PullRequestMode, BranchPrefix: fmt.Sprintf("p%d/", i)})
		} else {
			err = AddToolApproval(path, fmt.Sprintf("%s-%d", role, i))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestSeparateProcessWritersKeepEveryUpdate models the CLI, desktop and inline
// approval writers sharing one preferences file from separate processes.
func TestSeparateProcessWritersKeepEveryUpdate(t *testing.T) {
	requireIntegration(t)
	if os.Getenv(processWriterEnv) != "" {
		t.Skip("parent test")
	}
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	const count = 40
	roles := []string{"cli", "desktop", "save"}
	commands := make([]*exec.Cmd, 0, len(roles))
	for _, role := range roles {
		command := exec.Command(os.Args[0], "-test.run=^TestPreferencesProcessWriter$", "-test.count=1")
		command.Env = append(os.Environ(), processWriterEnv+"="+role,
			"AMUX_TEST_PREFERENCES_PATH="+path, "AMUX_TEST_PREFERENCES_COUNT="+strconv.Itoa(count))
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		commands = append(commands, command)
	}
	for _, command := range commands {
		if err := command.Wait(); err != nil {
			t.Fatalf("writer process failed: %v", err)
		}
	}
	rules, err := LoadToolApprovals(path)
	if err != nil {
		t.Fatal(err)
	}
	saved := map[string]bool{}
	for _, rule := range rules {
		saved[rule] = true
	}
	for _, role := range roles[:2] {
		for i := range count {
			if rule := fmt.Sprintf("%s-%d", role, i); !saved[rule] {
				t.Errorf("acknowledged rule %q was lost", rule)
			}
		}
	}
	if preferences, err := LoadPreferences(path); err != nil || preferences.BranchPrefix != fmt.Sprintf("p%d/", count-1) {
		t.Fatalf("acknowledged preference save lost: %+v, %v", preferences, err)
	}
}

func requireIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("set AMUX_INTEGRATION=1 to exercise real Git and process fixtures")
	}
}
