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

func TestMemoryOKFValidate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	document := "---\ntype: Decision\ntimestamp: 2020-01-01\n---\n# Citations\n"
	file := filepath.Join(t.TempDir(), "input.md")
	if err := os.WriteFile(file, []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{file, "-"} {
		t.Run(target, func(t *testing.T) {
			cmd := newCommand()
			var out bytes.Buffer
			cmd.Writer = &out
			cmd.ErrWriter = &bytes.Buffer{}
			cmd.Reader = strings.NewReader(document)
			if err := cmd.Run(context.Background(), []string{"amux", "memory", "okf", "validate", target}); err != nil {
				t.Fatal(err)
			}
			if got, want := out.String(), "<result status=\"okf_valid\" diagnostics=\"2\"/>\n"; got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
	for _, args := range [][]string{{"amux", "memory", "okf", "validate"}, {"amux", "memory", "okf", "validate", file, "extra"}, {"amux", "memory", "okf", "validate", "-"}} {
		cmd := newCommand()
		cmd.ExitErrHandler = func(context.Context, *cli.Command, error) {}
		cmd.Writer = &bytes.Buffer{}
		cmd.ErrWriter = &bytes.Buffer{}
		cmd.Reader = strings.NewReader("---\ntype: ''\n---\nbody\n")
		if err := cmd.Run(context.Background(), args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestMemoryOKFValidatePinnedOutput(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_MEMORY")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_MEMORY not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	doc := "---\ntype: Decision\ntimestamp: 2020-01-01\n---\n# Citations\n"
	env := os.Environ()
	env = append(env, "AGENT_MEMORY_NO_UPDATE=1")
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "AGENT_MEMORY_DIR", "AGENT_TOOLS_STATE_DIR"} {
		env = append(env, key+"="+home)
	}
	reference := exec.Command(binary, "okf", "validate", "-")
	reference.Dir = home
	reference.Env = env
	reference.Stdin = strings.NewReader(doc)
	want, err := reference.Output()
	if err != nil {
		t.Fatal(err)
	}
	command := newCommand()
	var out bytes.Buffer
	command.Writer = &out
	command.ErrWriter = &bytes.Buffer{}
	command.Reader = strings.NewReader(doc)
	if err := command.Run(context.Background(), []string{"amux", "memory", "okf", "validate", "-"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != string(want) {
		t.Fatalf("native %q reference %q", out.String(), want)
	}
	invalid := "---\ntype: ''\n---\nbody\n"
	reference = exec.Command(binary, "okf", "validate", "-")
	reference.Dir, reference.Env, reference.Stdin = home, env, strings.NewReader(invalid)
	want, err = reference.CombinedOutput()
	if err == nil {
		t.Fatal("reference accepted invalid type")
	}
	command = newCommand()
	command.ExitErrHandler = func(context.Context, *cli.Command, error) {}
	var stderr bytes.Buffer
	command.Writer, command.ErrWriter, command.Reader = &bytes.Buffer{}, &stderr, strings.NewReader(invalid)
	if err := command.Run(context.Background(), []string{"amux", "memory", "okf", "validate", "-"}); err == nil {
		t.Fatal("accepted invalid type")
	}
	if stderr.String() != string(want) {
		t.Fatalf("native error %q reference %q", stderr.String(), want)
	}
}

func TestMemoryOKFValidatePinnedNegativeCases(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_MEMORY")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_MEMORY not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	invalid := filepath.Join(home, "invalid.md")
	if err := os.WriteFile(invalid, []byte{0xff}, 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(home, "missing.md")
	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{"invalid file", []string{invalid}, ""},
		{"invalid stdin", []string{"-"}, string([]byte{0xff})},
		{"missing", []string{missing}, ""},
		{"directory", []string{home}, ""},
		{"missing argument", nil, ""},
		{"extra argument", []string{invalid, "extra"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := os.Environ()
			env = append(env, "AGENT_MEMORY_NO_UPDATE=1")
			for _, key := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "AGENT_MEMORY_DIR", "AGENT_TOOLS_STATE_DIR"} {
				env = append(env, key+"="+home)
			}
			refArgs := append([]string{"okf", "validate"}, tc.args...)
			ref := exec.Command(binary, refArgs...)
			ref.Dir, ref.Env, ref.Stdin = home, env, strings.NewReader(tc.stdin)
			want, refErr := ref.CombinedOutput()
			if refErr == nil {
				t.Fatal("reference unexpectedly succeeded")
			}
			var refExit *exec.ExitError
			if !errors.As(refErr, &refExit) {
				t.Fatal(refErr)
			}
			command := newCommand()
			command.ExitErrHandler = func(context.Context, *cli.Command, error) {}
			var out, stderr bytes.Buffer
			command.Writer, command.ErrWriter, command.Reader = &out, &stderr, strings.NewReader(tc.stdin)
			args := append([]string{"amux", "memory", "okf", "validate"}, tc.args...)
			err := command.Run(context.Background(), args)
			var nativeExit cli.ExitCoder
			if !errors.As(err, &nativeExit) {
				t.Fatalf("native error %v", err)
			}
			if nativeExit.ExitCode() != refExit.ExitCode() {
				t.Fatalf("native status %d, reference %d", nativeExit.ExitCode(), refExit.ExitCode())
			}
			expected := string(want)
			for _, executable := range []string{"memory", "memory.exe"} {
				expected = strings.ReplaceAll(expected, "Usage: "+executable+" okf validate <FILE>", "Usage: amux memory okf validate <FILE>")
			}
			if stderr.String() != expected || out.Len() != 0 {
				t.Fatalf("native stdout=%q stderr=%q, reference=%q", out.String(), stderr.String(), expected)
			}
		})
	}
}
