package hud

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/desktop/chat"
)

func TestCopyTaskIDUsesCurrentFullID(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	id := "01a20ee8-d968-767d-8e91-75a69b4fb0a4"
	button := copyTaskIDButton(func() string { return id })
	button.OnTapped()
	if got := app.Clipboard().Content(); got != id {
		t.Fatalf("clipboard = %q, want %q", got, id)
	}
}

func TestRenderedConversationTextCanBeCopied(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	view := &UI{}
	user := view.renderItem(chat.Item{Kind: "message", Role: "user", Text: "Copy part of this message"}, false)
	if !messageLabel(user).Selectable {
		t.Fatal("the user's own text cannot be selected")
	}
	source := "**Bold** answer"
	assistant := view.renderItem(chat.Item{Kind: "message", Role: "assistant", Text: source}, false)
	var copySource *widget.Button
	var find func(fyne.CanvasObject)
	find = func(object fyne.CanvasObject) {
		switch node := object.(type) {
		case *widget.Button:
			copySource = node
		case *fyne.Container:
			for _, child := range node.Objects {
				find(child)
			}
		}
	}
	find(assistant)
	if copySource == nil {
		t.Fatal("formatted agent message has no copy button")
	}
	copySource.OnTapped()
	if got := app.Clipboard().Content(); got != source {
		t.Errorf("copied agent message\n Recv: %#v\n Want %#v", got, source)
	}
}

func TestMarkdownTextFormatsAgentMessages(t *testing.T) {
	tests := []struct {
		name      string
		text      string
		wantText  string
		wantTable bool
		wantLink  string
	}{
		{name: "bold markers are not shown", text: "**From Stormwind**, take the boat.", wantText: "From Stormwind, take the boat."},
		{name: "link shows its label", text: "[Tanaris map](https://example.test/map)", wantText: "Tanaris map", wantLink: "https://example.test/map"},
		{name: "table", text: "| Zone | Level |\n| --- | --- |\n| Tanaris | 40 |", wantText: "Tanaris", wantTable: true},
		{name: "image becomes a link", text: "![chart](https://example.test/chart.png)", wantText: "chart", wantLink: "https://example.test/chart.png"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rich := markdownText(tt.text)
			table, link := false, ""
			var walk func([]widget.RichTextSegment)
			walk = func(segments []widget.RichTextSegment) {
				for _, segment := range segments {
					switch node := segment.(type) {
					case *widget.TableSegment:
						table = true
					case *widget.HyperlinkSegment:
						link = node.URL.String()
					case *widget.ParagraphSegment:
						walk(node.Texts)
					case *widget.ImageSegment:
						t.Errorf("message would load an image from %v", node.Source)
					}
				}
			}
			walk(rich.Segments)
			if got := rich.String(); !strings.Contains(got, tt.wantText) || strings.Contains(got, "**") || table != tt.wantTable || link != tt.wantLink {
				t.Errorf("markdownText(%q)\n Recv: text=%#v table=%v link=%#v\n Want text containing %#v table=%v link=%#v", tt.text, got, table, link, tt.wantText, tt.wantTable, tt.wantLink)
			}
		})
	}
}
