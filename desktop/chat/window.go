package chat

import "strings"

// WindowLines is how many lines of transcript text a view shows at first, and
// how many more each "Read more" reveals.
const WindowLines = 50

// Window is the newest part of a transcript that fits a line budget.
type Window struct {
	// Items are oldest first. The first may hold only the last lines of its text.
	Items []Item
	// More reports that loaded text remains above the window.
	More bool
}

// Lines counts the lines of text the items occupy.
func Lines(items []Item) int {
	total := 0
	for _, item := range items {
		total += itemLines(item)
	}
	return total
}

// itemLines counts a tool call or a system block as one line because it renders
// collapsed, and an item without text as none.
func itemLines(item Item) int {
	if item.Kind == "tool" || item.Kind == "system" {
		return 1
	}
	text := strings.TrimRight(item.Text, "\n")
	if strings.TrimSpace(text) == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

// TailLines selects the newest items whose text amounts to at most lines
// lines. An item that does not fit whole keeps its last lines.
func TailLines(items []Item, lines int) Window {
	start := len(items)
	var window Window
	for ; start > 0; start-- {
		item := items[start-1]
		count := itemLines(item)
		if count > lines {
			if lines > 0 {
				item.Text = lastLines(item.Text, lines)
				window.Items = append(window.Items, item)
			}
			break
		}
		lines -= count
	}
	window.More = start > 0
	window.Items = append(window.Items, items[start:]...)
	return window
}

func lastLines(text string, lines int) string {
	end := len(strings.TrimRight(text, "\n"))
	for i := end - 1; i >= 0; i-- {
		if text[i] == '\n' {
			if lines--; lines == 0 {
				return text[i+1:]
			}
		}
	}
	return text
}
