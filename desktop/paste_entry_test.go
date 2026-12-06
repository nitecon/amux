package desktop

import (
	"testing"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
	gatewayclient "github.com/nitecon/amux/gateway/client"
)

func TestPasteEntryAttachesImagesAndKeepsTextPastes(t *testing.T) {
	fynetest.NewApp()
	original := readClipboardImage
	t.Cleanup(func() { readClipboardImage = original })
	readClipboardImage = func() []byte { return []byte("image") }

	var entry *pasteEntry
	uploads := 0
	entry = newPasteEntry(func([]byte) {
		uploads++
		entry.insertAttachment([]string{"first", "second"}[uploads-1])
	})
	entry.SetText("see ")
	entry.CursorColumn = 4

	entry.TypedShortcut(&fyne.ShortcutPaste{Clipboard: placeholderClipboard("")})
	entry.TypedShortcut(&fyne.ShortcutPaste{Clipboard: placeholderClipboard(" and ")})
	entry.TypedShortcut(&fyne.ShortcutPaste{Clipboard: placeholderClipboard("")})
	if entry.Text != "see Item_paste-1 and Item_paste-2" || uploads != 2 {
		t.Fatalf("text=%q uploads=%d", entry.Text, uploads)
	}

	want := "only Item_paste-2 and Item_paste-9\n\nAttachments:\nItem_paste-2: " + gatewayclient.AttachmentScheme + "second"
	if got := entry.withAttachments("only Item_paste-2 and Item_paste-9"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := entry.withAttachments("no placeholders"); got != "no placeholders" {
		t.Fatalf("text without placeholders changed to %q", got)
	}
}
