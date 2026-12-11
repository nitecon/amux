package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestMemoryModelCommands(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	ctx := context.Background()

	t.Run("help", func(t *testing.T) {
		var output bytes.Buffer
		command := newCommand()
		command.Writer = &output
		command.ErrWriter = &bytes.Buffer{}
		if err := command.Run(ctx, []string{"amux", "memory", "models", "--help"}); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"install", "check", "Download and verify pinned memory inference assets"} {
			if !strings.Contains(output.String(), want) {
				t.Fatalf("help missing %q: %s", want, output.String())
			}
		}
	})

	t.Run("rejects arguments", func(t *testing.T) {
		for _, subcommand := range []string{"install", "check"} {
			command := newCommand()
			command.Writer = &bytes.Buffer{}
			command.ErrWriter = &bytes.Buffer{}
			args := []string{"amux", "memory", "models", subcommand, "unexpected"}
			if err := command.Run(ctx, args); err == nil {
				t.Fatalf("%s accepted extra arguments", subcommand)
			}
		}
	})

	t.Run("check reports missing local assets without downloading", func(t *testing.T) {
		var output bytes.Buffer
		command := newCommand()
		command.Writer = &output
		command.ErrWriter = &bytes.Buffer{}
		err := command.Run(ctx, []string{"amux", "memory", "models", "check"})
		if err == nil || !strings.Contains(err.Error(), "inference asset") {
			t.Fatalf("check error = %v, want missing local inference asset", err)
		}
		if strings.Contains(output.String(), "ready") {
			t.Fatalf("check reported readiness without assets: %q", output.String())
		}
	})
}
