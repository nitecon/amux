package hud

import (
	"context"
	"image/color"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/desktop/chat"
)

const noticeLifetime = 15 * time.Second
const noticeFade = 500 * time.Millisecond

// notice tracks presentation only; dismissing a notice never deletes events.
type notice struct {
	revision                               string
	eligible, hovered, expanded, dismissed bool
	expires                                time.Time
	overlay                                *canvas.Rectangle
}

func (n *notice) update(item chat.Item, now time.Time) bool {
	eligible := !item.Failed || item.Resolved
	if n.revision != item.LastEventID || n.eligible != eligible {
		n.revision, n.eligible, n.dismissed = item.LastEventID, eligible, false
		n.expires = time.Time{}
	}
	n.expanded = item.Expanded
	if !eligible || n.hovered || n.expanded {
		n.expires = time.Time{}
	} else if n.expires.IsZero() && !n.dismissed {
		n.expires = now.Add(noticeLifetime)
	}
	alpha := uint8(0)
	if !n.expires.IsZero() && !now.Before(n.expires) {
		elapsed := now.Sub(n.expires)
		if elapsed >= noticeFade {
			n.dismissed = true
			n.expires = time.Time{}
		} else {
			alpha = uint8(255 * elapsed / noticeFade)
		}
	}
	if n.overlay != nil {
		fill := chatBackground
		fill.A = alpha
		if n.overlay.FillColor != fill {
			n.overlay.FillColor = fill
			n.overlay.Refresh()
		}
	}
	return n.dismissed
}

func (n *notice) hover(hovered bool) {
	n.hovered = hovered
	// Give readers a full interval after leaving the notice.
	n.expires = time.Time{}
	if n.overlay != nil {
		n.overlay.FillColor = color.Transparent
		n.overlay.Refresh()
	}
}

func (u *UI) watchNotices(ctx context.Context) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			u.dispatch(func() {
				if ctx.Err() != nil {
					return
				}
				now := time.Now()
				for _, n := range u.notices {
					if n.eligible && !n.dismissed && !n.hovered && !n.expanded && (n.expires.IsZero() || !now.Before(n.expires)) {
						u.refreshTranscript()
						return
					}
				}
			})
		}
	}
}

// noticeSurface receives hover events over the card; noticeButton forwards
// hover while the pointer is over its independently interactive child.
type noticeSurface struct {
	widget.BaseWidget
	content fyne.CanvasObject
	notice  *notice
}

func (s *noticeSurface) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(container.NewStack(s.content, s.notice.overlay))
}
func (s *noticeSurface) MouseIn(*desktop.MouseEvent)    { s.notice.hover(true) }
func (s *noticeSurface) MouseMoved(*desktop.MouseEvent) {}
func (s *noticeSurface) MouseOut()                      { s.notice.hover(false) }

type noticeButton struct {
	widget.Button
	onHover func(bool)
}

func (b *noticeButton) MouseIn(e *desktop.MouseEvent) {
	b.Button.MouseIn(e)
	if b.onHover != nil {
		b.onHover(true)
	}
}
func (b *noticeButton) MouseOut() {
	b.Button.MouseOut()
	if b.onHover != nil {
		b.onHover(false)
	}
}
