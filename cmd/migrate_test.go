package main

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestMigrationArgumentsFailBeforeGatewayOrDesktop(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--source", "unused"}, "requires --migrate"},
		{[]string{"--apply"}, "requires --migrate"},
		{[]string{"--migrate", "unknown"}, "unsupported migration"},
		{[]string{"--migrate", "memory"}, "requires --source and --mapping"},
		{[]string{"--migrate", "memory", "memory", "list"}, "cannot be combined"},
		{[]string{"--apply", "memory", "list"}, "cannot be combined"},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			cmd := newCommand()
			cmd.Writer, cmd.ErrWriter = io.Discard, io.Discard
			err := cmd.Run(context.Background(), append([]string{"amux"}, tc.args...))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}
