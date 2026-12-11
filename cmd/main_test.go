package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/nitecon/amux/tools"
)

func TestReportAmbiguousResourceErrorPreservesWindowsURIs(t *testing.T) {
	first := `symbol://\\?\C:\Users\fixture\scratch/a.go#Area:fn`
	second := `symbol://\\?\C:\Users\fixture\scratch/b.go#Area:fn`
	snapshot := &tools.KnowledgeSnapshot{Resources: []tools.KnowledgeResource{
		{URI: first, Title: "Area", Kind: "symbol/fn"},
		{URI: second, Title: "Area", Kind: "symbol/fn"},
	}}
	_, err := snapshot.Resolve("Area")
	if err == nil {
		t.Fatal("expected ambiguity")
	}
	var output bytes.Buffer
	reportCommandError(&output, fmt.Errorf("refs: %w", err))
	want := "refs: knowledge resource \"Area\" is ambiguous; candidates: " + first + " (symbol/fn), " + second + " (symbol/fn)\n"
	if output.String() != want {
		t.Fatalf("stderr = %q, want %q", output.String(), want)
	}
	for _, candidate := range strings.Split(strings.TrimSuffix(strings.SplitN(output.String(), "candidates: ", 2)[1], "\n"), ", ") {
		uri := strings.TrimSuffix(candidate, " (symbol/fn)")
		resource, err := snapshot.Resolve(uri)
		if err != nil || resource == nil || resource.URI != uri {
			t.Fatalf("copied URI %q did not resolve: %v %v", uri, resource, err)
		}
	}
}

func TestLegacyEntryPointsAreRejected(t *testing.T) {
	for _, args := range [][]string{
		{"mcp"}, {"client", "run"}, {"server"}, {"server", "run"}, {"server", "--database", "amux.db"}, {"server", "--listen", "127.0.0.1:0"}, {"server", "peering-key"},
		{"worker", "run"}, {"messages"}, {"tasks"}, {"submit-work"}, {"work-submission"},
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
