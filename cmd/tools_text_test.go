package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

func runTextCommand(t *testing.T, args []string, stdin string) (string, string, error) {
	t.Helper()
	command := newCommand()
	var stdout, stderr bytes.Buffer
	command.Writer = &stdout
	command.ErrWriter = &stderr
	command.Reader = strings.NewReader(stdin)
	command.ExitErrHandler = func(context.Context, *cli.Command, error) {}
	err := command.Run(context.Background(), append([]string{"amux"}, args...))
	return stdout.String(), stderr.String(), err
}

func textExitCode(err error) (int, bool) {
	var exit cli.ExitCoder
	if !errors.As(err, &exit) {
		return 0, false
	}
	return exit.ExitCode(), true
}

func TestToolsGrepWiresFiltersModesAndExitCodes(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "match.txt"), []byte("foo foo\nbar\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runTextCommand(t, []string{
		"tools", "--directory", directory, "grep", "--fixed", "--count",
		"foo", "match.txt", "--include", "*.txt", "--glob", "match*",
	}, "")
	if err != nil || stderr != "" || stdout != "count: match.txt: 2\n" {
		t.Fatalf("grep output=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if err := os.WriteFile(filepath.Join(directory, "alpha,beta"), []byte("comma literal\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err = runTextCommand(t, []string{
		"tools", "--directory", directory, "grep", "comma", "alpha,beta", "--include", "alpha,beta",
	}, "")
	if err != nil || stderr != "" || stdout != "match: alpha,beta:1:1: comma literal\n" {
		t.Fatalf("comma glob output=%q stderr=%q err=%v", stdout, stderr, err)
	}

	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "grep", "missing", "match.txt"}, "")
	if code, ok := textExitCode(err); !ok || code != 1 || stderr != "" || stdout != "" {
		t.Fatalf("no-match stdout=%q stderr=%q err=%v code=%d", stdout, stderr, err, code)
	}

	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "grep", "[", "match.txt"}, "")
	if code, ok := textExitCode(err); !ok || code != 2 || stdout != "" || !strings.Contains(stderr, "invalid-expression") {
		t.Fatalf("invalid regex stdout=%q stderr=%q err=%v code=%d", stdout, stderr, err, code)
	}
}

func TestToolsGrepReadsStdinAndContextFlags(t *testing.T) {
	directory := t.TempDir()
	stdout, stderr, err := runTextCommand(t, []string{"tools", "--directory", directory, "grep", "needle", "-"}, "before\nneedle here\nafter\n")
	if err != nil || stderr != "" || stdout != "match: <stdin>:2:1: needle here\n" {
		t.Fatalf("stdin grep output=%q stderr=%q err=%v", stdout, stderr, err)
	}

	if err := os.WriteFile(filepath.Join(directory, "context.txt"), []byte("first\nneedle\nlast\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "grep", "needle", "context.txt", "-C", "1"}, "")
	if err != nil || stderr != "" || !strings.Contains(stdout, "context-before: context.txt:1: first\n") || !strings.Contains(stdout, "context-after: context.txt:3: last\n") {
		t.Fatalf("context grep output=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

func TestToolsGrepProjectCountingFailureDoesNotLoseResult(t *testing.T) {
	directory, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.WriteFile(filepath.Join(directory, "match.txt"), []byte("needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runTextCommand(t, []string{"tools", "--directory", directory, "grep", "--project", "local", "needle", "match.txt"}, "")
	if err != nil || stderr != "" || stdout != "match: match.txt:1:1: needle\n" {
		t.Fatalf("grep output=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

func TestToolsSedPreviewWriteAndReadonlyLineForms(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "edit.txt")
	original := []byte("foo foo\r\nsecond line\nthird line")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := runTextCommand(t, []string{"tools", "--directory", directory, "sed", `s/foo/bar/g`, "edit.txt"}, "")
	if err != nil || stderr != "" || strings.Count(stdout, "preview:") != 2 || !strings.Contains(stdout, "summary:") {
		t.Fatalf("preview output=%q stderr=%q err=%v", stdout, stderr, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("default preview mutated input: %q %v", data, err)
	}

	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "sed", "--fixed", "foo", "bar", "edit.txt", "--write"}, "")
	if err != nil || stderr != "" || !strings.Contains(stdout, "write:") {
		t.Fatalf("write output=%q stderr=%q err=%v", stdout, stderr, err)
	}
	data, err = os.ReadFile(path)
	if err != nil || string(data) != "bar foo\r\nsecond line\nthird line" {
		t.Fatalf("fixed write data=%q err=%v", data, err)
	}

	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "sed", "-n", "2,3p", "edit.txt"}, "")
	if err != nil || stderr != "" || stdout != "second line\nthird line" {
		t.Fatalf("sed print output=%q stderr=%q err=%v", stdout, stderr, err)
	}
	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "sed", "--line", "1:1", "edit.txt"}, "")
	if err != nil || stderr != "" || stdout != "bar foo\r\n" {
		t.Fatalf("sed read output=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

func TestToolsSedLineModeClassifiesUnicodeNamesAndInvalidDelimiters(t *testing.T) {
	directory := t.TempDir()
	unicodeName := "sλ-not-an-expression.txt"
	if err := os.WriteFile(filepath.Join(directory, unicodeName), []byte("Unicode path\nsecond line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runTextCommand(t, []string{"tools", "--directory", directory, "sed", "--line", "1:1", unicodeName}, "")
	if err != nil || stderr != "" || stdout != "Unicode path\n" {
		t.Fatalf("Unicode filename read output=%q stderr=%q err=%v", stdout, stderr, err)
	}

	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "sed", `sλ/foo/`, unicodeName}, "")
	if code, ok := textExitCode(err); !ok || code != 2 || stdout != "" || !strings.Contains(stderr, "invalid-expression: delimiter `λ`") {
		t.Fatalf("invalid delimiter stdout=%q stderr=%q err=%v code=%d", stdout, stderr, err, code)
	}
}

func TestToolsTextHelpDocumentsRegexLimits(t *testing.T) {
	for _, name := range []string{"grep", "sed"} {
		stdout, _, err := runTextCommand(t, []string{"tools", name, "--help"}, "")
		if err != nil || !strings.Contains(stdout, "Nested classes") || !strings.Contains(stdout, "set-operation classes") || !strings.Contains(stdout, "negated Unicode classes") || !strings.Contains(stdout, "Unicode word boundaries") || !strings.Contains(stdout, "unsupported") || strings.Contains(stdout, "look-around") || strings.Contains(stdout, "backreferences") || strings.Contains(stdout, "RE2") {
			t.Fatalf("%s help missing regex limitations: output=%q err=%v", name, stdout, err)
		}
	}
}

func TestToolsTextPinnedCLIParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	directory := t.TempDir()
	for name, contents := range map[string]string{
		"match.txt":  "foo foo\nbar\n",
		"alpha,beta": "comma literal\n",
		"edit.txt":   "foo foo\r\nsecond line\nthird line",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	checks := []struct {
		name      string
		reference []string
		native    []string
	}{
		{
			name:      "grep count",
			reference: []string{"grep", "--fixed", "--count", "foo", "match.txt"},
			native:    []string{"tools", "grep", "--fixed", "--count", "foo", "match.txt"},
		},
		{
			name:      "grep no match exit",
			reference: []string{"grep", "missing", "match.txt"},
			native:    []string{"tools", "grep", "missing", "match.txt"},
		},
		{
			name:      "literal comma include glob",
			reference: []string{"grep", "comma", "alpha,beta", "--include", "alpha,beta"},
			native:    []string{"tools", "grep", "comma", "alpha,beta", "--include", "alpha,beta"},
		},
		{
			name:      "sed preview",
			reference: []string{"sed", `s/foo/bar/g`, "edit.txt"},
			native:    []string{"tools", "sed", `s/foo/bar/g`, "edit.txt"},
		},
		{
			name:      "sed readonly print",
			reference: []string{"sed", "-n", "2,3p", "edit.txt"},
			native:    []string{"tools", "sed", "-n", "2,3p", "edit.txt"},
		},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			refOut, refErr, refCode := runPinnedAgentTools(t, binary, directory, check.reference)
			nativeArgs := append([]string{check.native[0], "--directory", directory}, check.native[1:]...)
			nativeOut, nativeErr, nativeRunErr := runTextCommand(t, nativeArgs, "")
			nativeCode := 0
			if nativeRunErr != nil {
				var exit cli.ExitCoder
				if !errors.As(nativeRunErr, &exit) {
					t.Fatalf("native command error %v", nativeRunErr)
				}
				nativeCode = exit.ExitCode()
			}
			if nativeOut != refOut || nativeErr != refErr || nativeCode != refCode {
				t.Fatalf("native=(%q,%q,%d), pinned=(%q,%q,%d)", nativeOut, nativeErr, nativeCode, refOut, refErr, refCode)
			}
		})
	}
}

func runPinnedAgentTools(t *testing.T, binary, directory string, args []string) (string, string, int) {
	t.Helper()
	absoluteBinary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "agent-tools-state")
	values := map[string]string{
		"HOME": home, "USERPROFILE": home,
		"XDG_DATA_HOME":         filepath.Join(root, "xdg-data"),
		"XDG_CONFIG_HOME":       filepath.Join(root, "xdg-config"),
		"XDG_CACHE_HOME":        filepath.Join(root, "xdg-cache"),
		"AGENT_TOOLS_STATE_DIR": state, "AGENT_TOOLS_NO_UPDATE": "1",
		"AGENT_MEMORY_NO_UPDATE": "1", "GIT_CONFIG_NOSYSTEM": "1",
	}
	env := make([]string, 0, len(os.Environ())+len(values))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		replaced := false
		for selected := range values {
			replaced = replaced || strings.EqualFold(key, selected)
		}
		if !replaced {
			env = append(env, entry)
		}
	}
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "AGENT_TOOLS_STATE_DIR", "AGENT_TOOLS_NO_UPDATE", "AGENT_MEMORY_NO_UPDATE", "GIT_CONFIG_NOSYSTEM"} {
		value := values[key]
		env = append(env, key+"="+value)
	}
	command := exec.CommandContext(t.Context(), absoluteBinary, args...)
	command.Dir = directory
	command.Env = env
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	code := 0
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("run pinned agent-tools: %v", err)
		}
		code = exit.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

func TestToolsTextPayloadFilesAndDeferredStdin(t *testing.T) {
	dir := t.TempDir()
	for name, value := range map[string][]byte{"p": []byte("cat"), "r": []byte("dog\nnext"), "data.txt": []byte("cat cat\n"), "bad": {0xff}} {
		if err := os.WriteFile(filepath.Join(dir, name), value, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name     string
		args     []string
		contains string
		fail     bool
	}{
		{"grep file", []string{"grep", "--pattern-file", "p", "--include", "data.txt"}, "cat cat", false},
		{"sed files", []string{"sed", "--pattern-file", "p", "--replacement-file", "r", "data.txt"}, "cat => dog", false},
		{"regex replacement file", []string{"sed", "--regex", "cat", "--replacement-file", "r", "data.txt"}, "cat => dog", false},
		{"invalid utf8", []string{"sed", "--pattern-file", "bad", "--replace", "x", "data.txt"}, "stream did not contain valid UTF-8", true},
		{"missing grep file", []string{"grep", "--pattern-file", "missing"}, "pattern-file is not valid UTF-8: missing", true},
		{"missing replacement", []string{"sed", "--pattern-file", "p", "data.txt"}, "--pattern-file requires --replace or --replacement-file", true},
		{"deferred grep", []string{"grep", "--pattern-stdin"}, "stdin payload modes are deferred", true},
		{"deferred sed", []string{"sed", "--replacement-stdin", "data.txt"}, "stdin payload modes are deferred", true},
		{"write stdin precedence", []string{"sed", "--replacement-stdin", "--write", "s/a/b/", "-"}, "--write cannot target stdin", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"tools", "--directory", dir}, tc.args...)
			out, stderr, err := runTextCommand(t, args, "stdin must not be consumed")
			if tc.fail {
				if code, ok := textExitCode(err); !ok || code != 2 || out != "" || !strings.Contains(stderr, tc.contains) {
					t.Fatalf("got %q %q %v", out, stderr, err)
				}
			} else if err != nil || stderr != "" || !strings.Contains(out, tc.contains) {
				t.Fatalf("got %q %q %v", out, stderr, err)
			}
		})
	}
}

func TestToolsTextPayloadPinnedParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	dir := t.TempDir()
	for name, value := range map[string][]byte{"p": []byte("cat"), "r": []byte("dog\nnext"), "data.txt": []byte("cat cat\n"), "bad": {0xff}} {
		if err := os.WriteFile(filepath.Join(dir, name), value, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"grep", "--pattern-file", "p", "--include", "data.txt"},
		{"grep", "--pattern-file", "p", "data.txt"},
		{"grep", "--pattern-file", "bad"},
		{"grep", "--pattern-file", "missing"},
		{"grep", "--pattern-file", "directory", "data.txt"},
		{"grep", "--pattern-stdin", "cat", "data.txt"},
		{"sed", "--pattern-file", "p", "--replacement-file", "r", "data.txt"},
		{"sed", "--regex", "cat", "--replacement-file", "r", "data.txt"},
		{"sed", "--pattern-file", "p", "--replace", "dog", "data.txt"},
		{"sed", "--pattern-file", "bad", "--replace", "dog", "data.txt"},
		{"sed", "--pattern-file", "missing", "--replace", "dog", "data.txt"},
		{"sed", "--pattern-file", "directory", "--replace", "dog", "data.txt"},
		{"sed", "--pattern-file", "p", "data.txt"},
		{"sed", "--pattern-file", "p", "--regex", "cat", "--replace", "dog", "data.txt"},
		{"sed", "--regex", "cat", "--pattern-file", "p", "--replacement-file", "missing", "data.txt"},
		{"sed", "--regex", "cat", "--replacement-file", "directory", "data.txt"},
		{"sed", "--fixed", "cat", "dog", "--pattern-file", "p", "data.txt"},
		{"sed", "--replacement-file", "r", "s/cat/dog/", "data.txt"},
		{"sed", "--fixed", "-", "dog", "--write", "data.txt"},
		{"sed", "--pattern-stdin", "data.txt"},
		{"sed", "--replacement-stdin", "data.txt"},
		{"sed", "--replacement-stdin", "--write", "s/a/b/", "-"},
		{"sed", "--replacement-stdin", "--line", "1:1", "data.txt"},
		{"sed", "--pattern-file", "p", "--replace", "dog", "--replacement-file", "r", "data.txt"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			wantOut, wantErr, wantCode := runPinnedAgentTools(t, binary, dir, args)
			wantErr = normalizeReferenceTextUsage(wantErr, args[0])
			native := append([]string{"tools", "--directory", dir}, args...)
			out, stderr, err := runTextCommand(t, native, "")
			code := 0
			if err != nil {
				var ok bool
				code, ok = textExitCode(err)
				if !ok {
					t.Fatal(err)
				}
			}
			if out != wantOut || stderr != wantErr || code != wantCode {
				t.Fatalf("native=(%q,%q,%d) reference=(%q,%q,%d)", out, stderr, code, wantOut, wantErr, wantCode)
			}
		})
	}
}

func normalizeReferenceTextUsage(stderr, command string) string {
	for _, executable := range []string{"agent-tools", "agent-tools.exe"} {
		stderr = strings.Replace(stderr, "\nUsage: "+executable+" "+command+" ", "\nUsage: amux tools "+command+" ", 1)
	}
	return stderr
}

func TestToolsSedPayloadWritePinnedParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{"p": "cat", "r": "dog\r\nnext", "data": "cat cat\r\nunchanged\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"sed", "--pattern-file", "p", "--replacement-file", "r", "--write", "--global", "data"}
	out, stderr, code := runPinnedAgentTools(t, binary, dir, args)
	reference, err := os.ReadFile(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data"), []byte("cat cat\r\nunchanged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	nativeArgs := append([]string{"tools", "--directory", dir}, args...)
	actualOut, actualErr, runErr := runTextCommand(t, nativeArgs, "")
	actualCode := 0
	if runErr != nil {
		var ok bool
		actualCode, ok = textExitCode(runErr)
		if !ok {
			t.Fatal(runErr)
		}
	}
	actual, err := os.ReadFile(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if out != actualOut || stderr != actualErr || code != actualCode || !bytes.Equal(reference, actual) {
		t.Fatalf("reference (%q,%q,%d,%q), native (%q,%q,%d,%q)", out, stderr, code, reference, actualOut, actualErr, actualCode, actual)
	}
}

func TestToolsTextConflictUsageNamesNativeCommand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"tools", "grep", "--pattern-file", "p", "data"}, "\nUsage: amux tools grep --pattern-file <FILE> [PATTERN] [PATHS]...\n"},
		{[]string{"tools", "sed", "--regex", "cat", "--replace", "dog", "--replacement-file", "r", "data"}, "\nUsage: amux tools sed --regex <PATTERN> --replace <REPLACEMENT> <EXPRESSION> [PATHS]...\n"},
	} {
		out, stderr, err := runTextCommand(t, tc.args, "")
		if code, ok := textExitCode(err); !ok || code != 2 || out != "" || !strings.Contains(stderr, tc.want) || strings.Contains(stderr, "Usage: agent-tools") {
			t.Fatalf("%v: stdout=%q stderr=%q error=%v", tc.args, out, stderr, err)
		}
	}
}

func TestReferenceTextUsageNormalizationIsLimitedToUsageLine(t *testing.T) {
	for _, executable := range []string{"agent-tools", "agent-tools.exe"} {
		raw := "error: " + executable + " remains literal\n\nUsage: " + executable + " grep --pattern-file <FILE> [PATTERN] [PATHS]...\n"
		want := "error: " + executable + " remains literal\n\nUsage: amux tools grep --pattern-file <FILE> [PATTERN] [PATHS]...\n"
		if got := normalizeReferenceTextUsage(raw, "grep"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}
