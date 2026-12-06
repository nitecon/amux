package tools

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestTextOperationsPreviewWriteAndDrift(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "example.txt")
	original := []byte("\xef\xbb\xbffoo foo\r\nkeep foo\n")
	if err := os.WriteFile(path, original, 0640); err != nil {
		t.Fatal(err)
	}
	result, err := Grep(context.Background(), dir, "foo", GrepOptions{TextTargets: TextTargets{Paths: []string{"example.txt"}, Limit: 1000}, Fixed: true})
	if err != nil || strings.Count(result.Output, "match:") != 3 {
		t.Fatalf("grep: %+v %v", result, err)
	}
	opts := SedOptions{TextTargets: TextTargets{Paths: []string{"example.txt"}, Limit: 1000}, Fixed: true, Global: true, Line: "1:1"}
	result, err = Sed(context.Background(), dir, "foo", "bar", opts)
	if err != nil || strings.Count(result.Output, "preview:") != 2 {
		t.Fatalf("preview: %+v %v", result, err)
	}
	data, _ := os.ReadFile(path)
	if !bytes.Equal(data, original) {
		t.Fatal("preview mutated file")
	}
	opts.Write = true
	result, err = Sed(context.Background(), dir, "foo", "bar", opts)
	if err != nil || !strings.Contains(result.Output, "replacements=2") {
		t.Fatalf("write: %+v %v", result, err)
	}
	data, _ = os.ReadFile(path)
	if string(data) != "\xef\xbb\xbfbar bar\r\nkeep foo\n" {
		t.Fatalf("write bytes %q", data)
	}
	files, err := textFiles(context.Background(), dir, opts.TextTargets)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("external update"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := textAtomicWrite(files[0], []byte("stale")); err == nil {
		t.Fatal("accepted drift")
	}
	data, _ = os.ReadFile(path)
	if string(data) != "external update" {
		t.Fatal("drift overwrote newer content")
	}
}

func TestGrepStdin(t *testing.T) {
	got, err := Grep(context.Background(), t.TempDir(), "λ", GrepOptions{TextTargets: TextTargets{Paths: []string{"-"}, Limit: 1000}, Input: strings.NewReader("aλ\n")})
	if err != nil || got.Output != "match: <stdin>:1:2: aλ\n" || got.ExitCode != 0 {
		t.Fatalf("stdin: %+v %v", got, err)
	}
	_, err = Grep(context.Background(), t.TempDir(), "x", GrepOptions{TextTargets: TextTargets{Paths: []string{"-"}, Limit: 1000}, Input: bytes.NewReader([]byte{0xff})})
	if err == nil || !strings.Contains(err.Error(), "stdin is not valid UTF-8") {
		t.Fatalf("invalid stdin: %v", err)
	}
}

func TestSedReadOnlyForms(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source.txt")
	original := []byte("first\r\nsecond\nthird")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := SedRead(context.Background(), root, []string{"source.txt"}, "2:")
	if err != nil || got.Output != "second\nthird" {
		t.Fatalf("line range: %+v %v", got, err)
	}
	got, err = SedPrint(context.Background(), root, []string{"source.txt"}, "1,2p")
	if err != nil || got.Output != "first\r\nsecond\n" {
		t.Fatalf("print script: %+v %v", got, err)
	}
	if _, err := SedPrint(context.Background(), root, []string{"source.txt"}, "1d"); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unsupported script: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("read-only form changed input: %q %v", data, err)
	}
}

func TestParseSedExpression(t *testing.T) {
	pattern, replacement, global, ignoreCase, err := ParseSedExpression(`s|a\|b|x\|y|gi`)
	if err != nil || pattern != "a|b" || replacement != "x|y" || !global || !ignoreCase {
		t.Fatalf("expression: %q %q %v %v %v", pattern, replacement, global, ignoreCase, err)
	}
	for _, expression := range []string{"s/a/b/gg", "s/a/b/q", "s/a", "p"} {
		if _, _, _, _, err := ParseSedExpression(expression); err == nil {
			t.Errorf("accepted %q", expression)
		}
	}
}
func TestTextUnsupportedCasesFailExplicitly(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if err := os.WriteFile(filepath.Join(dir, "unicode.txt"), []byte("word café\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := Grep(context.Background(), dir, `\bword\b`, GrepOptions{TextTargets: TextTargets{Limit: 1000}})
	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("regex error %v", err)
	}
}
func TestTextReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	native, reference, home := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, dir := range []string{native, reference} {
		for name, contents := range map[string][]byte{"a.txt": []byte("Alpha alpha\r\nAlpha beta\n"), "b.txt": []byte("not found\n"), "bad.bin": {0, 1, 2}} {
			if err := os.WriteFile(filepath.Join(dir, name), contents, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	env := referenceAgentToolsEnv(t, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"))
	run := func(args ...string) TextResult {
		cmd := exec.Command(binary, args...)
		cmd.Dir = reference
		cmd.Env = env
		out, err := cmd.Output()
		code := 0
		if err != nil {
			if e, ok := err.(*exec.ExitError); ok {
				code = e.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		return TextResult{string(out), code}
	}
	targets := TextTargets{Paths: []string{"a.txt"}, Limit: 1000}
	for _, tt := range []struct {
		name    string
		args    []string
		options GrepOptions
	}{
		{"matches", []string{"grep", "Alpha", "a.txt"}, GrepOptions{TextTargets: targets}},
		{"ignore case", []string{"grep", "alpha", "a.txt", "-i"}, GrepOptions{TextTargets: targets, IgnoreCase: true}},
		{"count", []string{"grep", "Alpha", "a.txt", "--count"}, GrepOptions{TextTargets: targets, Count: true}},
		{"context", []string{"grep", "beta", "a.txt", "-B", "1"}, GrepOptions{TextTargets: targets, Before: 1}},
		{"binary", []string{"grep", "Alpha", "bad.bin"}, GrepOptions{TextTargets: TextTargets{Paths: []string{"bad.bin"}, Limit: 1000}}},
		{"filter", []string{"grep", "Alpha", ".", "--include", "*.txt"}, GrepOptions{TextTargets: TextTargets{Paths: []string{"."}, Include: []string{"*.txt"}, Limit: 1000}}},
		{"without match", []string{"grep", "Alpha", "b.txt", "-L"}, GrepOptions{TextTargets: TextTargets{Paths: []string{"b.txt"}, Limit: 1000}, FilesWithoutMatch: true}},
		{"limit", []string{"grep", "Alpha", "a.txt", "--limit", "1"}, GrepOptions{TextTargets: TextTargets{Paths: []string{"a.txt"}, Limit: 1}}},
	} {
		t.Run("grep/"+tt.name, func(t *testing.T) {
			pattern := "Alpha"
			if tt.name == "ignore case" {
				pattern = "alpha"
			}
			if tt.name == "context" {
				pattern = "beta"
			}
			got, err := Grep(context.Background(), native, pattern, tt.options)
			want := run(tt.args...)
			if err != nil || got != want {
				t.Fatalf("native %+v (%v), reference %+v", got, err, want)
			}
		})
	}
	for _, write := range []bool{false, true} {
		mode := "--preview"
		if write {
			mode = "--write"
		}
		want := run("sed", "--fixed", "Alpha", "Z", "a.txt", mode, "--global")
		got, err := Sed(context.Background(), native, "Alpha", "Z", SedOptions{TextTargets: targets, Fixed: true, Global: true, Write: write})
		if err != nil || got != want {
			t.Fatalf("sed %s: native %+v (%v), reference %+v", mode, got, err, want)
		}
		if write {
			a, _ := os.ReadFile(filepath.Join(native, "a.txt"))
			b, _ := os.ReadFile(filepath.Join(reference, "a.txt"))
			if !bytes.Equal(a, b) {
				t.Fatalf("write bytes %q != %q", a, b)
			}
		}
	}
}

func TestTextTraversalReferenceIgnoreParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	native, reference, home := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "ignored-git-config"))
	global := filepath.Join(home, "global-ignore")
	if err := os.WriteFile(global, []byte("global.txt\nglobal-keep.txt\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n excludesFile = "+strconv.Quote(global)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{native, reference} {
		searchGit(t, root, "init")
		files := map[string]string{".rgignore": "rg-only.txt\n", ".gitignore": "git-only.txt\nforced.txt\n", "global.txt": "needle\n", "git-only.txt": "needle\n", "rg-only.txt": "needle\n", "nested/.gitignore": "!global-keep.txt\n", "nested/.ignore": "subignore.txt\n!forced.txt\n", "nested/subignore.txt": "needle\n", "nested/forced.txt": "needle\n", "nested/global-keep.txt": "needle\n", "nested/visible.txt": "needle\n"}
		for path, body := range files {
			abs := filepath.Join(root, path)
			if err := os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	cmd := exec.Command(binary, "grep", "--fixed", "needle", ".")
	cmd.Dir = reference
	cmd.Env = referenceAgentToolsEnv(t, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, "ignored-git-config"))
	out, refErr := cmd.Output()
	if refErr != nil {
		t.Fatalf("reference: %v", refErr)
	}
	got, err := Grep(context.Background(), native, "needle", GrepOptions{TextTargets: TextTargets{Paths: []string{"."}, Limit: 1000}, Fixed: true})
	if err != nil || got.ExitCode != 0 || got.Output != string(out) {
		t.Fatalf("native %+v (%v), reference %q", got, err, out)
	}
	if !strings.Contains(got.Output, "rg-only.txt") {
		t.Fatal("pinned binary ignores .rgignore; traversal unexpectedly used it")
	}
}

func TestTextTraversalPermissionFailure(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("Unix permission test")
	}
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "config"))
	if err := os.WriteFile(filepath.Join(root, "visible.txt"), []byte("needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "secret"), []byte("needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0700)
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("host can read mode-000 directories")
	}
	got, err := Grep(context.Background(), root, "needle", GrepOptions{TextTargets: TextTargets{Limit: 1000}, Fixed: true})
	if err != nil || got.ExitCode != 3 || !strings.Contains(got.Output, "visible.txt") || !strings.Contains(got.Output, "warning: traversal-error") {
		t.Fatalf("partial traversal: %+v %v", got, err)
	}
	if binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS"); binary != "" {
		binary, err = filepath.Abs(binary)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "grep", "--fixed", "needle", ".")
		cmd.Dir = root
		cmd.Env = referenceAgentToolsEnv(t, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, "config"))
		out, err := cmd.Output()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 3 || !strings.Contains(string(out), "visible.txt") || !strings.Contains(string(out), "warning: traversal-error") {
			t.Fatalf("reference partial traversal: %q %v", out, err)
		}
	}
}

func TestTextTraversalGitIgnoreWithoutRepository(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	native, reference, home := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "git", "ignore"), []byte("global.txt\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{native, reference} {
		for name, body := range map[string]string{".gitignore": "ignored.txt\n", "ignored.txt": "needle\n", "global.txt": "needle\n", "keep.txt": "needle\n"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	cmd := exec.Command(binary, "grep", "--fixed", "needle", ".")
	cmd.Dir = reference
	cmd.Env = referenceAgentToolsEnv(t, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+home)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Grep(context.Background(), native, "needle", GrepOptions{TextTargets: TextTargets{Limit: 1000}, Fixed: true})
	if err != nil || got.Output != string(out) || got.ExitCode != 0 {
		t.Fatalf("native %+v %v, reference %q", got, err, out)
	}
}

func TestTextUnreadableFileContinues(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("Unix permission test")
	}
	root := t.TempDir()
	readable := filepath.Join(root, "a.txt")
	locked := filepath.Join(root, "b.txt")
	if err := os.WriteFile(readable, []byte("needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(locked, []byte("needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0600)
	if _, err := os.ReadFile(locked); err == nil {
		t.Skip("host can read mode-000 files")
	}
	got, err := Grep(context.Background(), root, "needle", GrepOptions{TextTargets: TextTargets{Paths: []string{"a.txt", "b.txt"}, Limit: 1000}, Fixed: true})
	if err != nil || got.ExitCode != 3 || !strings.Contains(got.Output, "match: a.txt") || !strings.Contains(got.Output, "skip: warning: traversal-error b.txt") || !strings.Contains(got.Output, "skipped=1 warnings=1") {
		t.Fatalf("partial file read: %+v %v", got, err)
	}
	if binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS"); binary != "" {
		binary, err = filepath.Abs(binary)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "grep", "--fixed", "needle", "a.txt", "b.txt")
		cmd.Dir = root
		cmd.Env = referenceAgentToolsEnv(t)
		out, err := cmd.Output()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 3 || !strings.Contains(string(out), "match: a.txt") || !strings.Contains(string(out), "skip: warning: traversal-error b.txt") || !strings.Contains(string(out), "skipped=1 warnings=1") {
			t.Fatalf("reference partial file read: %q %v", out, err)
		}
	}
}

func TestTextTraversalParentIgnoreWithRepository(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	roots := []string{}
	for range 2 {
		parent := t.TempDir()
		root := filepath.Join(parent, "repo")
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parent, ".gitignore"), []byte("outer.txt\n"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"outer.txt", "keep.txt"} {
			if err := os.WriteFile(filepath.Join(root, f), []byte("needle\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		searchGit(t, root, "init")
		roots = append(roots, root)
	}
	cmd := exec.Command(binary, "grep", "--fixed", "needle", ".")
	cmd.Dir = roots[1]
	cmd.Env = referenceAgentToolsEnv(t, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+home)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Grep(context.Background(), roots[0], "needle", GrepOptions{TextTargets: TextTargets{Limit: 1000}, Fixed: true})
	if err != nil || got.Output != string(out) || got.ExitCode != 0 {
		t.Fatalf("native %+v %v, reference %q", got, err, out)
	}
}

func TestTextUnicodeClassesAndReadReference(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	native, reference, home := t.TempDir(), t.TempDir(), t.TempDir()
	for _, root := range []string{native, reference} {
		if err := os.WriteFile(filepath.Join(root, "unicode.txt"), []byte("café १२\u00a0界\nⒶ\u200dX x_3\n💖 + -\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "other.txt"), []byte("one\ntwo\nthree\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	env := referenceAgentToolsEnv(t, "HOME="+home, "USERPROFILE="+home)
	run := func(args ...string) TextResult {
		cmd := exec.Command(binary, args...)
		cmd.Dir = reference
		cmd.Env = env
		out, err := cmd.Output()
		code := 0
		if err != nil {
			if e, ok := err.(*exec.ExitError); ok {
				code = e.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		return TextResult{string(out), code}
	}
	for _, pattern := range []string{`\w+`, `\W+`, `\d+`, `\D+`, `\s+`, `\S+`, `[\w]+`, `[^\d]+`, `[\D]+`, `[\s]+`, `\d\w`, `\\w`} {
		want := run("grep", pattern, "unicode.txt")
		got, err := Grep(context.Background(), native, pattern, GrepOptions{TextTargets: TextTargets{Paths: []string{"unicode.txt"}, Limit: 1000}})
		if err != nil || got != want {
			t.Errorf("grep %q: native %+v (%v), reference %+v", pattern, got, err, want)
		}
	}
	for _, lines := range []string{"1:2", "2:", ":2", "2:2"} {
		want := run("sed", "--line", lines, "unicode.txt", "other.txt")
		got, err := SedRead(context.Background(), native, []string{"unicode.txt", "other.txt"}, lines)
		if err != nil || got != want {
			t.Errorf("sed --line %q: native %+v (%v), reference %+v", lines, got, err, want)
		}
	}
	for _, script := range []string{"2p", "1,2p", "2,$p"} {
		want := run("sed", "-n", script, "other.txt")
		got, err := SedPrint(context.Background(), native, []string{"other.txt"}, script)
		if err != nil || got != want {
			t.Errorf("sed -n %q: native %+v (%v), reference %+v", script, got, err, want)
		}
	}
	want := run("sed", "--regex", `\d+`, "--replace", "N", "unicode.txt", "--preview", "--global")
	got, err := Sed(context.Background(), native, `\d+`, "N", SedOptions{TextTargets: TextTargets{Paths: []string{"unicode.txt"}, Limit: 1000}, Global: true})
	if err != nil || got != want {
		t.Errorf("unicode sed: native %+v (%v), reference %+v", got, err, want)
	}
}

func TestBoundaryWritePreflightProtectsWholeBatch(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "a.txt")
	second := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(first, []byte("foo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("foo café\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := Sed(context.Background(), dir, `\bfoo\b`, "bar", SedOptions{TextTargets: TextTargets{Paths: []string{"a.txt", "b.txt"}, Limit: 1000}, Write: true})
	if err == nil || !strings.Contains(err.Error(), "Unicode word boundaries") {
		t.Fatalf("unsupported batch: %v", err)
	}
	for path, want := range map[string]string{first: "foo\n", second: "foo café\n"} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("batch changed %s: %q %v", path, got, err)
		}
	}
}

func TestTextRegexReferenceAndDiagnostics(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("foo foobar yoo\nalpha foo\nlast\r"), 0600); err != nil {
		t.Fatal(err)
	}
	env := referenceAgentToolsEnv(t)
	run := func(args ...string) (string, string, int) {
		cmd := exec.Command(binary, args...)
		cmd.Dir = dir
		cmd.Env = env
		var out, stderr bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if e, ok := err.(*exec.ExitError); ok {
				code = e.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		return out.String(), stderr.String(), code
	}
	for _, pattern := range []string{`\bfoo\b`, `\Boo`, `a*`, `\bfoo`, `\\b`} {
		out, stderr, code := run("grep", pattern, "sample.txt")
		got, err := Grep(context.Background(), dir, pattern, GrepOptions{TextTargets: TextTargets{Paths: []string{"sample.txt"}, Limit: 1000}})
		if err != nil || stderr != "" || got.Output != out || got.ExitCode != code {
			t.Errorf("grep %q: got %+v (%v), ref %q %q %d", pattern, got, err, out, stderr, code)
		}
	}
	for _, tc := range []struct{ pattern, replacement string }{{`(foo)`, `$1X`}, {`(foo)`, `$01`}, {`(foo)`, `$0`}, {`(foo)`, `$1x`}, {`(foo)`, `$missing`}, {`(foo)`, `${1}X`}, {`(^y)|(y)`, `${1}-${2}`}, {`a*`, `Z`}, {`\bfoo\b`, `bar`}} {
		out, stderr, code := run("sed", "--regex", tc.pattern, "--replace", tc.replacement, "sample.txt", "--global")
		got, err := Sed(context.Background(), dir, tc.pattern, tc.replacement, SedOptions{TextTargets: TextTargets{Paths: []string{"sample.txt"}, Limit: 1000}, Global: true})
		if err != nil || stderr != "" || got.Output != out || got.ExitCode != code {
			t.Errorf("sed %q %q: got %+v (%v), ref %q %q %d", tc.pattern, tc.replacement, got, err, out, stderr, code)
		}
	}
	for _, tc := range []struct{ pattern, replacement string }{{`(foo)`, `${missing}`}, {`(foo)`, `$2`}, {`(foo)`, `${}`}, {`(foo)`, `${unclosed`}} {
		_, stderr, code := run("sed", "--regex", tc.pattern, "--replace", tc.replacement, "sample.txt")
		_, err := Sed(context.Background(), dir, tc.pattern, tc.replacement, SedOptions{TextTargets: TextTargets{Paths: []string{"sample.txt"}, Limit: 1000}})
		if code != 2 || err == nil || err.Error()+"\n" != stderr {
			t.Errorf("invalid replacement %q: got %v, ref %q %d", tc.replacement, err, stderr, code)
		}
	}
	_, stderr, code := run("grep", "foo", "missing.txt")
	_, err = Grep(context.Background(), dir, "foo", GrepOptions{TextTargets: TextTargets{Paths: []string{"missing.txt"}, Limit: 1000}})
	if code != 2 || err == nil || err.Error()+"\n" != stderr {
		t.Errorf("invalid path got %v, reference %q %d", err, stderr, code)
	}
	for _, expr := range []string{"s/foo/Z/g", "s/foo/Z/g/ignored", "s/foo/Z/i", "s", "s//Z/", "p", "s/foo/Z/gg"} {
		out, stderr, code := run("sed", expr, "sample.txt")
		pattern, replacement, global, ignoreCase, err := ParseSedExpression(expr)
		if err != nil {
			if code != 2 || err.Error()+"\n" != stderr {
				t.Errorf("expression %q: got %v, reference %q %d", expr, err, stderr, code)
			}
			continue
		}
		got, err := Sed(context.Background(), dir, pattern, replacement, SedOptions{TextTargets: TextTargets{Paths: []string{"sample.txt"}, Limit: 1000}, Global: global, IgnoreCase: ignoreCase})
		if err != nil || stderr != "" || got.Output != out || got.ExitCode != code {
			t.Errorf("expression %q: got %+v %v, reference %q %q %d", expr, got, err, out, stderr, code)
		}
	}
}

func TestTextWritePartialFailureReference(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("Unix permission test")
	}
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
		for _, dir := range []string{"locked", "writable"} {
			if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, dir, "file.txt"), []byte("needle\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(filepath.Join(root, "locked"), 0555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(filepath.Join(root, "locked"), 0700)
	}
	probe := filepath.Join(native, "locked", "probe")
	f, probeErr := os.Create(probe)
	if probeErr == nil {
		f.Close()
		os.Remove(probe)
		t.Skip("host can write mode-0555 directories")
	}
	got, err := Sed(context.Background(), native, "needle", "thread", SedOptions{TextTargets: TextTargets{Paths: []string{"locked/file.txt", "writable/file.txt"}, Limit: 1000}, Fixed: true, Write: true})
	if err != nil || got.ExitCode != 3 || !strings.Contains(got.Output, "error: write-failed locked/file.txt:") || !strings.Contains(got.Output, "errors=1") || !strings.Contains(got.Output, "write: ") {
		t.Fatalf("native partial write: %+v %v", got, err)
	}
	cmd := exec.Command(binary, "sed", "--fixed", "needle", "thread", "locked/file.txt", "writable/file.txt", "--write")
	cmd.Dir = reference
	cmd.Env = referenceAgentToolsEnv(t)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 || !strings.Contains(string(out), "error: write-failed locked/file.txt:") || !strings.Contains(string(out), "errors=1") || !strings.Contains(string(out), "write: ") {
		t.Fatalf("reference partial write: %q %v", out, err)
	}
	for _, relative := range []string{"locked/file.txt", "writable/file.txt"} {
		a, e1 := os.ReadFile(filepath.Join(native, relative))
		b, e2 := os.ReadFile(filepath.Join(reference, relative))
		if e1 != nil || e2 != nil || !bytes.Equal(a, b) {
			t.Fatalf("partial write %s: %q %q %v %v", relative, a, b, e1, e2)
		}
	}
}

func TestTextWriteRejectsSymlinkRetargetToHardlink(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	link := filepath.Join(root, "selected")
	if err := os.WriteFile(first, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(first, second); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := os.Symlink(first, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	files, err := textFiles(context.Background(), root, TextTargets{Paths: []string{"selected"}, Limit: 1000})
	if err != nil || len(files) != 1 || files[0].skip != "" {
		t.Fatalf("preflight: %+v %v", files, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	if err := textAtomicWrite(files[0], []byte("replacement")); !errors.Is(err, errTextDrift) {
		t.Fatalf("retarget accepted: %v", err)
	}
	for _, path := range []string{first, second} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "original" {
			t.Fatalf("retarget overwrote %s: %q %v", path, data, err)
		}
	}
}

type textForbiddenReader struct{}

func (textForbiddenReader) Read([]byte) (int, error) { panic("invalid invocation read stdin") }

func TestGrepStdinReferenceAndValidation(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	input := "alpha foo\nfoo beta\n"
	cmd := exec.Command(binary, "grep", `\bfoo\b`, "-")
	cmd.Dir = dir
	cmd.Env = referenceAgentToolsEnv(t)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Grep(context.Background(), dir, `\bfoo\b`, GrepOptions{TextTargets: TextTargets{Paths: []string{"-"}, Limit: 1000}, Input: strings.NewReader(input)})
	if err != nil || got.ExitCode != 0 || got.Output != string(out) {
		t.Fatalf("stdin got %+v %v, reference %q", got, err, out)
	}
	_, err = Grep(context.Background(), dir, "x", GrepOptions{TextTargets: TextTargets{Paths: []string{"-"}, Limit: 0}, Input: textForbiddenReader{}})
	if err == nil || err.Error() != "error: invalid-input: --limit must be greater than zero" {
		t.Fatalf("zero limit: %v", err)
	}
}

func TestTextRegexDialectDoesNotSilentlyRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.txt")
	original := []byte("a b & - ~\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{`[a&&b]`, `[a--b]`, `[a~~b]`, `[a[b]]`, `[[:alpha:]&&[a]]`, `\Qa\E`} {
		t.Run(pattern, func(t *testing.T) {
			targets := TextTargets{Paths: []string{"sample.txt"}, Limit: 1000}
			if _, err := Grep(context.Background(), dir, pattern, GrepOptions{TextTargets: targets}); err == nil {
				t.Fatalf("grep accepted incompatible pattern %q", pattern)
			}
			if _, err := Sed(context.Background(), dir, pattern, "X", SedOptions{TextTargets: targets, Write: true, Global: true}); err == nil {
				t.Fatalf("sed accepted incompatible pattern %q", pattern)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, original) {
				t.Fatalf("input changed: %q, %v", got, err)
			}
		})
	}
	// Escaped operators and fixed-string patterns remain literal.
	for _, tc := range []struct {
		pattern string
		fixed   bool
	}{{`[\&\&]`, false}, {`[[:alpha:]]`, false}, {`[a&&b]`, true}, {`\Qa\E`, true}} {
		if _, _, err := textMatcher(tc.pattern, tc.fixed, false); err != nil {
			t.Errorf("literal %q: %v", tc.pattern, err)
		}
	}
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set for reference checks")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	env := referenceAgentToolsEnv(t)
	for _, tc := range []struct {
		pattern string
		code    int
	}{{`[a&&b]`, 1}, {`[a--b]`, 0}, {`[a~~b]`, 0}, {`[a[b]]`, 0}, {`[[:alpha:]&&[a]]`, 0}, {`\Qa\E`, 2}} {
		cmd := exec.Command(binary, "grep", tc.pattern, "sample.txt")
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		code := 0
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatal(err)
			}
			code = exit.ExitCode()
		}
		if code != tc.code {
			t.Errorf("reference %q: exit %d, want %d: %s", tc.pattern, code, tc.code, out)
		}
	}
}

func TestTextPayloadPreservesBytesAndAcceptsAbsolutePaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "payload")
	contents := "λ\r\nline\n\x00"
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"payload", path} {
		got, err := TextPayload(t.Context(), dir, name)
		if err != nil || got != contents {
			t.Fatalf("payload %q=%q %v", name, got, err)
		}
	}
	if err := os.WriteFile(path, []byte{0xff}, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := TextPayload(t.Context(), dir, "payload"); err == nil || !strings.Contains(err.Error(), "valid UTF-8") {
		t.Fatalf("invalid UTF-8: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := TextPayload(ctx, dir, "payload"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}
