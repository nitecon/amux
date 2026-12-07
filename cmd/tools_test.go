package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestToolsCommandsUseSelectedCheckout(t *testing.T) {
	directory := t.TempDir()
	file := filepath.Join(directory, "design notes.md")
	content := "# Top\nbody\n## Heading with spaces\nsection body\n## Next\nnext body\n"
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "read with literal filename and range",
			args: []string{"tools", "--directory", directory, "read", "--lines", "3:4", "design notes.md"},
			want: "## Heading with spaces\nsection body\n",
		},
		{
			name: "outline",
			args: []string{"tools", "--directory", directory, "doc", "outline", "design notes.md"},
			want: "# Top (L1)\n  ## Heading with spaces (L3)\n  ## Next (L5)\n",
		},
		{
			name: "section with literal heading",
			args: []string{"tools", "--directory", directory, "doc", "section", "design notes.md", "Heading with spaces"},
			want: "## Heading with spaces\nsection body\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			command := newCommand()
			var output bytes.Buffer
			command.Writer = &output
			command.ErrWriter = &bytes.Buffer{}
			if err := command.Run(context.Background(), append([]string{"amux"}, tt.args...)); err != nil {
				t.Fatal(err)
			}
			if got := output.String(); got != tt.want {
				t.Fatalf("output = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestToolsCommandsRequireArguments(t *testing.T) {
	for _, args := range [][]string{
		{"tools", "index", "unexpected"},
		{"tools", "symbols"},
		{"tools", "read"},
		{"tools", "doc", "outline"},
		{"tools", "doc", "section", "file.md"},
	} {
		command := newCommand()
		command.Writer = &bytes.Buffer{}
		command.ErrWriter = &bytes.Buffer{}
		if err := command.Run(context.Background(), append([]string{"amux"}, args...)); err == nil {
			t.Errorf("accepted missing arguments for %q", args)
		}
	}
}
