package mcp

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLogFileTailReturnsNewestMatchingLinesWithoutColour(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		limit    int
		contains string
		want     []string
	}{
		{name: "newest lines within the limit", content: "a\nb\nc\n", limit: 2, want: []string{"b", "c"}},
		{name: "colour sequences are removed", content: "\x1b[31mERR\x1b[0m slot stopped\n", limit: 5, want: []string{"ERR slot stopped"}},
		{name: "filter keeps matching lines only", content: "task 1\nother\ntask 2\n", limit: 5, contains: "task", want: []string{"task 1", "task 2"}},
		{name: "empty file", limit: 5, want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "client.log")
			if err := os.WriteFile(path, []byte(tt.content), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := logFileTail(path, tt.limit, tt.contains)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("logFileTail(%d, %q)\n Recv: %#v, %v\n Want %#v", tt.limit, tt.contains, got, err, tt.want)
			}
		})
	}
}
