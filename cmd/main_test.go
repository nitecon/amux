package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
)

func TestLegacyEntryPointsAreRejected(t *testing.T) {
	for _, args := range [][]string{
		{"mcp"}, {"client", "run"}, {"server"}, {"server", "run"}, {"server", "--database", "amux.db"}, {"server", "--listen", "127.0.0.1:0"}, {"server", "peering-key"},
		{"worker", "run"}, {"messages"}, {"submit-work"}, {"work-submission"},
		{"--update"}, {"--finish-update"}, {"--reload-config"}, {"--generate-client-config"}, {"--generate-server-config"},
	} {
		cmd := newCommand()
		cmd.Writer, cmd.ErrWriter = io.Discard, io.Discard
		if err := cmd.Run(context.Background(), append([]string{"amux"}, args...)); err == nil {
			t.Fatalf("accepted removed CLI entry point %q", args)
		}
	}
}

func TestDesktopRejectsRemovedStartupFlags(t *testing.T) {
	for _, name := range []string{
		"project", "project-dir", "conversation", "preferences", "work-preferences",
		"gateway-preferences", "gateway-state-dir", "state", "run-id",
	} {
		t.Run(name, func(t *testing.T) {
			cmd := newCommand()
			cmd.Writer, cmd.ErrWriter = io.Discard, io.Discard
			err := cmd.Run(context.Background(), []string{"amux", "--" + name + "=example"})
			if err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
				t.Fatalf("expected the CLI to reject --%s, got %v", name, err)
			}
		})
	}
}

func TestToolsOKFOperandUsage(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing", nil, "error: the following required arguments were not provided:\n  <PATH>"},
		{"extra", []string{".", "extra"}, "error: unexpected argument 'extra' found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"tools", "okf", "validate"}, tc.args...)
			stdout, stderr, err := runTextCommand(t, args, "")
			code, ok := textExitCode(err)
			want := tc.want + "\n\nUsage: amux tools okf validate <PATH>\n\nFor more information, try '--help'.\n"
			if !ok || code != 2 || stdout != "" || stderr != want {
				t.Fatalf("stdout=%q stderr=%q error=%v", stdout, stderr, err)
			}
		})
	}
}

func TestToolsOKFOperandPinnedParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	for _, tc := range []struct {
		name string
		args []string
	}{{"missing", nil}, {"extra", []string{".", "extra"}}} {
		t.Run(tc.name, func(t *testing.T) {
			directory := t.TempDir()
			refArgs := append([]string{"okf", "validate"}, tc.args...)
			refOut, refErr, refCode := runPinnedAgentTools(t, binary, directory, refArgs)
			args := append([]string{"tools", "okf", "validate"}, tc.args...)
			out, stderr, err := runTextCommand(t, args, "")
			code, ok := textExitCode(err)
			if !ok {
				t.Fatalf("native exit: %v", err)
			}
			for _, executable := range []string{"agent-tools", "agent-tools.exe"} {
				refErr = strings.ReplaceAll(refErr, "Usage: "+executable+" okf validate <PATH>", "Usage: amux tools okf validate <PATH>")
			}
			if out != refOut || stderr != refErr || code != refCode {
				t.Fatalf("native=(%q,%q,%d), pinned=(%q,%q,%d)", out, stderr, code, refOut, refErr, refCode)
			}
		})
	}
}

func TestAmuxProcessHelper(t *testing.T) {
	if os.Getenv("AMUX_GO_CLI_TEST") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{"amux"}, os.Args[i+1:]...)
			main()
			return
		}
	}
	os.Exit(2)
}
