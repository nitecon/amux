package chat

import (
	"fmt"
	"strings"
	"testing"
)

func numberedLines(prefix string, count int) string {
	lines := make([]string, count)
	for i := range lines {
		lines[i] = fmt.Sprintf("%s%d", prefix, i+1)
	}
	return strings.Join(lines, "\n")
}

func TestTailLines(t *testing.T) {
	message := func(id string, lines int) Item {
		return Item{ID: id, Kind: "message", Role: "assistant", Text: numberedLines(id+"-", lines)}
	}
	tool := Item{ID: "tool", Kind: "tool", ToolCallID: "tool", Text: numberedLines("output-", 400)}
	silent := Item{ID: "state", Kind: "state"}
	tests := []struct {
		name      string
		items     []Item
		lines     int
		wantIDs   []string
		wantFirst string
		wantLines int
		wantMore  bool
	}{
		{name: "empty transcript", lines: WindowLines, wantIDs: []string{}},
		{name: "short transcript", items: []Item{message("a", 3), message("b", 4)}, lines: WindowLines, wantIDs: []string{"a", "b"}, wantFirst: "a-1", wantLines: 7},
		{name: "exactly 50", items: []Item{message("a", 20), message("b", 30)}, lines: WindowLines, wantIDs: []string{"a", "b"}, wantFirst: "a-1", wantLines: 50},
		{name: "one line over", items: []Item{message("a", 21), message("b", 30)}, lines: WindowLines, wantIDs: []string{"a", "b"}, wantFirst: "a-2", wantLines: 50, wantMore: true},
		{name: "older item does not fit at all", items: []Item{message("a", 5), message("b", 50)}, lines: WindowLines, wantIDs: []string{"b"}, wantFirst: "b-1", wantLines: 50, wantMore: true},
		{name: "long single item", items: []Item{message("a", 120)}, lines: WindowLines, wantIDs: []string{"a"}, wantFirst: "a-71", wantLines: 50, wantMore: true},
		{name: "read more once", items: []Item{message("a", 120)}, lines: 2 * WindowLines, wantIDs: []string{"a"}, wantFirst: "a-21", wantLines: 100, wantMore: true},
		{name: "read more to the start", items: []Item{message("a", 120)}, lines: 3 * WindowLines, wantIDs: []string{"a"}, wantFirst: "a-1", wantLines: 120},
		{name: "read more crosses items", items: []Item{message("a", 40), message("b", 40), message("c", 40)}, lines: 2 * WindowLines, wantIDs: []string{"a", "b", "c"}, wantFirst: "a-21", wantLines: 100, wantMore: true},
		{name: "tool call is one line", items: []Item{message("a", 49), tool, message("b", 1)}, lines: WindowLines, wantIDs: []string{"a", "tool", "b"}, wantFirst: "a-2", wantLines: 50, wantMore: true},
		{name: "system block is one line", items: []Item{message("a", 49), {ID: "system", Kind: "system", Failed: true, Text: numberedLines("error-", 40), Steps: []string{"one", "two"}}, message("b", 1)}, lines: WindowLines, wantIDs: []string{"a", "system", "b"}, wantFirst: "a-2", wantLines: 50, wantMore: true},
		{name: "items without text are free", items: []Item{silent, message("a", 50), silent}, lines: WindowLines, wantIDs: []string{"state", "a", "state"}, wantLines: 50},
		{name: "trailing newline is not a line", items: []Item{{ID: "a", Kind: "message", Text: numberedLines("a-", 51) + "\n"}}, lines: WindowLines, wantIDs: []string{"a"}, wantFirst: "a-2", wantLines: 50, wantMore: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := TailLines(tt.items, tt.lines)
			ids := []string{}
			for _, item := range got.Items {
				ids = append(ids, item.ID)
			}
			if fmt.Sprint(ids) != fmt.Sprint(tt.wantIDs) {
				t.Errorf("TailLines(%d) items\n Recv: %#v\n Want %#v", tt.lines, ids, tt.wantIDs)
			}
			first := ""
			if len(got.Items) > 0 {
				first, _, _ = strings.Cut(got.Items[0].Text, "\n")
			}
			if first != tt.wantFirst {
				t.Errorf("TailLines(%d) first line\n Recv: %#v\n Want %#v", tt.lines, first, tt.wantFirst)
			}
			if lines := Lines(got.Items); lines != tt.wantLines {
				t.Errorf("TailLines(%d) lines\n Recv: %#v\n Want %#v", tt.lines, lines, tt.wantLines)
			}
			if got.More != tt.wantMore {
				t.Errorf("TailLines(%d) more\n Recv: %#v\n Want %#v", tt.lines, got.More, tt.wantMore)
			}
		})
	}
}
