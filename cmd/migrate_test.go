package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrateConversationsRoutesToConversationMigration(t *testing.T) {
	database := filepath.Join(t.TempDir(), "gateway.db")
	if err := os.WriteFile(database, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"migrate", "conversations"}, "database"},
		{[]string{"migrate", "conversations", "--database", database, "extra"}, "unexpected argument"},
		{[]string{"migrate", "conversations", "--database", database, "--apply"}, "initialize the Release B schema"},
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
