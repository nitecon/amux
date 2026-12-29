package hud

import (
	"testing"
	"time"

	"fyne.io/fyne/v2/canvas"
	fynetest "fyne.io/fyne/v2/test"
	"github.com/nitecon/amux/desktop/chat"
)

func TestNoticeLifetime(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	start := time.Unix(1, 0)
	tests := []struct {
		name          string
		item          chat.Item
		hover         bool
		wantDismissed bool
	}{
		{name: "information expires", item: chat.Item{LastEventID: "info"}, wantDismissed: true},
		{name: "unresolved error stays", item: chat.Item{LastEventID: "error", Failed: true}},
		{name: "resolved error expires", item: chat.Item{LastEventID: "error", Failed: true, Resolved: true}, wantDismissed: true},
		{name: "hover holds information", item: chat.Item{LastEventID: "info"}, hover: true},
		{name: "details hold information", item: chat.Item{LastEventID: "info", Expanded: true}},
		{name: "details hold resolved error", item: chat.Item{LastEventID: "error", Failed: true, Resolved: true, Expanded: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := &notice{overlay: canvas.NewRectangle(chatBackground)}
			n.hover(tt.hover)
			if n.update(tt.item, start) || n.update(tt.item, start.Add(noticeLifetime-time.Millisecond)) {
				t.Fatal("notice dismissed before 15 seconds")
			}
			if got := n.update(tt.item, start.Add(noticeLifetime+noticeFade)); got != tt.wantDismissed {
				t.Errorf("notice dismissed\n Recv: %#v\n Want %#v", got, tt.wantDismissed)
			}
		})
	}
}

func TestNoticeRestartsAfterChanges(t *testing.T) {
	tests := []struct {
		name   string
		change func(*notice, *chat.Item)
	}{
		{name: "new grouped event", change: func(_ *notice, item *chat.Item) { item.LastEventID = "new" }},
		{name: "recovery starts timer", change: func(n *notice, item *chat.Item) { n.eligible = false; item.Failed, item.Resolved = true, true }},
		{name: "leaving hover", change: func(n *notice, _ *chat.Item) { n.hover(true); n.hover(false) }},
		{name: "closing details", change: func(n *notice, _ *chat.Item) { n.expanded = true; n.expires = time.Time{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Unix(1, 0)
			item := chat.Item{LastEventID: "first"}
			n := &notice{}
			n.update(item, start)
			tt.change(n, &item)
			n.update(item, start.Add(14*time.Second))
			if n.update(item, start.Add(16*time.Second)) {
				t.Fatal("notice expired without a fresh interval")
			}
			if !n.update(item, start.Add(30*time.Second)) {
				t.Fatal("notice did not expire after the fresh interval")
			}
		})
	}
}
