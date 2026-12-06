package desktop

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"image/png"
	"regexp"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"golang.design/x/clipboard"
)

var pastePlaceholder = regexp.MustCompile(`Item_paste-\d+`)

// readClipboardImage returns the clipboard image as PNG, or nil without one.
var readClipboardImage = func() []byte {
	if clipboard.Init() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	image, _ := clipboard.Read(ctx, clipboard.FmtImage)
	return image
}

// pasteEntry shows a pasted clipboard image as an Item_paste-N placeholder.
// The owner uploads the image in attach and then calls insertAttachment.
// Pasted text keeps the normal entry behavior.
type pasteEntry struct {
	widget.Entry
	attach func(image []byte)
	items  map[string]string // placeholder to attachment ID
}

func newPasteEntry(attach func(image []byte)) *pasteEntry {
	e := &pasteEntry{Entry: widget.Entry{MultiLine: true, Wrapping: fyne.TextWrapWord}, attach: attach}
	e.ExtendBaseWidget(e)
	return e
}

func (e *pasteEntry) TypedShortcut(shortcut fyne.Shortcut) {
	if paste, ok := shortcut.(*fyne.ShortcutPaste); ok && e.attach != nil && !e.Disabled() && paste.Clipboard.Content() == "" {
		if image := readClipboardImage(); len(image) > 0 {
			e.attach(image)
			return
		}
	}
	e.Entry.TypedShortcut(shortcut)
}

// insertAttachment adds the next placeholder at the cursor.
func (e *pasteEntry) insertAttachment(id string) {
	if e.items == nil {
		e.items = make(map[string]string)
	}
	placeholder := fmt.Sprintf("Item_paste-%d", len(e.items)+1)
	e.items[placeholder] = id
	e.Entry.TypedShortcut(&fyne.ShortcutPaste{Clipboard: placeholderClipboard(placeholder)})
}

// withAttachments appends the reference for each placeholder still in text.
func (e *pasteEntry) withAttachments(text string) string {
	var trailer strings.Builder
	seen := make(map[string]bool)
	for _, placeholder := range pastePlaceholder.FindAllString(text, -1) {
		if id := e.items[placeholder]; id != "" && !seen[placeholder] {
			seen[placeholder] = true
			fmt.Fprintf(&trailer, "\n%s: %s%s", placeholder, gatewayclient.AttachmentScheme, id)
		}
	}
	if trailer.Len() == 0 {
		return text
	}
	return text + "\n\nAttachments:" + trailer.String()
}

type placeholderClipboard string

func (c placeholderClipboard) Content() string   { return string(c) }
func (c placeholderClipboard) SetContent(string) {}

// fitAttachment re-encodes a PNG over the attachment limit as JPEG.
func fitAttachment(image []byte) ([]byte, error) {
	if len(image) <= storage.MaxAttachmentBytes {
		return image, nil
	}
	decoded, err := png.Decode(bytes.NewReader(image))
	if err != nil {
		return nil, storage.ErrInvalidAttachment
	}
	var smaller bytes.Buffer
	if err := jpeg.Encode(&smaller, decoded, &jpeg.Options{Quality: 85}); err != nil || smaller.Len() > storage.MaxAttachmentBytes {
		return nil, storage.ErrInvalidAttachment
	}
	return smaller.Bytes(), nil
}

// uploadPastedImage stores a pasted image and returns its attachment ID.
func uploadPastedImage(ctx context.Context, client interface {
	UploadAttachment(context.Context, []byte) (string, error)
}, image []byte) (string, error) {
	image, err := fitAttachment(image)
	if err != nil {
		return "", err
	}
	return client.UploadAttachment(ctx, image)
}
