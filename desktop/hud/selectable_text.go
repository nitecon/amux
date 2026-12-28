package hud

import (
	"regexp"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

func selectableLabel(text string) *widget.Label {
	label := widget.NewLabel(text)
	label.Selectable = true
	return label
}

// wrappedLabel is a selectable label that wraps, so long text never widens a
// scrolled transcript past its viewport.
func wrappedLabel(text string) *widget.Label {
	label := selectableLabel(text)
	label.Wrapping = fyne.TextWrapWord
	return label
}

func copyTaskIDButton(taskID func() string) *widget.Button {
	return widget.NewButtonWithIcon("Copy task ID", theme.ContentCopyIcon(), func() {
		if app := fyne.CurrentApp(); app != nil {
			if id := taskID(); id != "" {
				app.Clipboard().SetContent(id)
			}
		}
	})
}

// markdownImage matches an inline Markdown image.
var markdownImage = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]+)[^)]*\)`)

// markdownSource prepares agent text for rendering: an image becomes a link,
// so showing a message never fetches a remote file.
func markdownSource(text string) string {
	return markdownImage.ReplaceAllString(text, "[$1]($2)")
}

// markdownText renders GitHub-flavoured Markdown, tables included, wrapped to
// the transcript width.
func markdownText(text string) *widget.RichText {
	rich := widget.NewRichTextFromMarkdown(markdownSource(text))
	rich.Wrapping = fyne.TextWrapWord
	return rich
}
