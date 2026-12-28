package hud

import (
	"embed"
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// WorkspaceTheme styles the native window and its snapshot fixtures.
func WorkspaceTheme() fyne.Theme {
	return workspaceTheme{Theme: theme.DarkTheme()}
}

type workspaceTheme struct {
	fyne.Theme
}

func (t workspaceTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameBackground, theme.ColorNameForegroundOnPrimary:
		return color.NRGBA{R: 11, G: 15, B: 23, A: 255}
	case theme.ColorNameInputBackground:
		return color.NRGBA{R: 16, G: 22, B: 33, A: 255}
	case theme.ColorNameButton, theme.ColorNameMenuBackground:
		return color.NRGBA{R: 18, G: 26, B: 39, A: 255}
	case theme.ColorNameInputBorder, theme.ColorNameSeparator, theme.ColorNameHover:
		return color.NRGBA{R: 30, G: 41, B: 59, A: 255}
	case theme.ColorNameScrollBar:
		return color.NRGBA{R: 61, G: 82, B: 112, A: 255}
	case theme.ColorNameScrollBarBackground:
		return color.NRGBA{R: 20, G: 29, B: 46, A: 255}
	case theme.ColorNamePlaceHolder:
		return color.NRGBA{R: 146, G: 161, B: 185, A: 255}
	case theme.ColorNameDisabled:
		return color.NRGBA{R: 108, G: 123, B: 146, A: 255}
	case theme.ColorNameForeground:
		return color.NRGBA{R: 203, G: 213, B: 225, A: 255}
	case theme.ColorNamePrimary:
		return color.NRGBA{R: 34, G: 211, B: 238, A: 255}
	case theme.ColorNameFocus, theme.ColorNameSelection:
		return color.NRGBA{R: 8, G: 51, B: 68, A: 255}
	default:
		return t.Theme.Color(name, variant)
	}
}

func (t workspaceTheme) Size(name fyne.ThemeSizeName) float32 {
	switch name {
	case theme.SizeNameInnerPadding:
		return 4
	case theme.SizeNameButtonRadius:
		return 5
	case theme.SizeNameScrollBar:
		return 7
	case theme.SizeNameScrollBarSmall:
		return 4
	case theme.SizeNamePadding:
		return 6
	case theme.SizeNameText:
		return 13
	default:
		return t.Theme.Size(name)
	}
}

// toolbarTheme keeps navigation and filtering compact while preserving the
// regular body and heading styles in task details and conversations.
type toolbarTheme struct {
	fyne.Theme
}

func (t toolbarTheme) Font(style fyne.TextStyle) fyne.Resource {
	style.Bold = false
	return t.Theme.Font(style)
}

func (t toolbarTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNamePrimary:
		return t.Theme.Color(theme.ColorNameSelection, variant)
	case theme.ColorNameForegroundOnPrimary:
		return t.Theme.Color(theme.ColorNamePrimary, variant)
	default:
		return t.Theme.Color(name, variant)
	}
}

// cardListTheme lets the cards draw their own selected outline and fill.
type cardListTheme struct {
	fyne.Theme
}

func (t cardListTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNameSelection {
		return color.Transparent
	}
	return t.Theme.Color(name, variant)
}

// The Chat view's palette: obsidian surfaces with a cyan accent, emerald for
// amux tools, orange for external tools, slate for lifecycle events, rose for
// failures and indigo for other machines.
var (
	chatInset        = color.NRGBA{R: 7, G: 10, B: 15, A: 255}
	chatBackground   = color.NRGBA{R: 10, G: 14, B: 20, A: 255}
	chatPanel        = color.NRGBA{R: 13, G: 18, B: 26, A: 255}
	chatCard         = color.NRGBA{R: 16, G: 22, B: 31, A: 255}
	chatRaised       = color.NRGBA{R: 21, G: 29, B: 41, A: 255}
	chatBorder       = color.NRGBA{R: 28, G: 37, B: 51, A: 255}
	chatBorderStrong = color.NRGBA{R: 39, G: 52, B: 71, A: 255}
	chatBright       = color.NRGBA{R: 241, G: 245, B: 249, A: 255}
	chatBody         = color.NRGBA{R: 203, G: 213, B: 225, A: 255}
	chatMuted        = color.NRGBA{R: 148, G: 163, B: 184, A: 255}
	chatDim          = color.NRGBA{R: 100, G: 116, B: 139, A: 255}
	chatCyan         = color.NRGBA{R: 34, G: 211, B: 238, A: 255}
	chatCyanText     = color.NRGBA{R: 103, G: 232, B: 249, A: 255}
	chatEmerald      = color.NRGBA{R: 52, G: 211, B: 153, A: 255}
	chatEmeraldText  = color.NRGBA{R: 110, G: 231, B: 183, A: 255}
	chatOrange       = color.NRGBA{R: 251, G: 146, B: 60, A: 255}
	chatOrangeText   = color.NRGBA{R: 253, G: 186, B: 116, A: 255}
	chatAmber        = color.NRGBA{R: 251, G: 191, B: 36, A: 255}
	chatSlate        = color.NRGBA{R: 120, G: 144, B: 172, A: 255}
	chatSlateText    = color.NRGBA{R: 186, G: 200, B: 220, A: 255}
	chatRose         = color.NRGBA{R: 251, G: 113, B: 133, A: 255}
	chatRoseText     = color.NRGBA{R: 253, G: 164, B: 175, A: 255}
	chatIndigo       = color.NRGBA{R: 129, G: 140, B: 248, A: 255}
	chatIndigoText   = color.NRGBA{R: 199, G: 210, B: 254, A: 255}
)

// tint returns a color at the given opacity, for fills and borders that let
// the surface below show through.
func tint(c color.NRGBA, alpha uint8) color.NRGBA {
	c.A = alpha
	return c
}

//go:embed icons/*.svg
var iconFiles embed.FS

func embeddedIcon(name string, fallback fyne.Resource) fyne.Resource {
	data, err := iconFiles.ReadFile("icons/" + name + ".svg")
	if err != nil {
		return fallback
	}
	return fyne.NewStaticResource(name+".svg", data)
}

// providerIcon is the provider's own mark.
func providerIcon(provider string) fyne.Resource {
	return embeddedIcon(provider, theme.AccountIcon())
}

// platformIcon is the mark of a machine's operating system: "linux", "macos"
// or "windows".
func platformIcon(platform string) fyne.Resource {
	return embeddedIcon(platform, theme.ComputerIcon())
}

func chatIcon(resource fyne.Resource, size float32) *canvas.Image {
	image := canvas.NewImageFromResource(resource)
	image.FillMode = canvas.ImageFillContain
	image.SetMinSize(fyne.NewSquareSize(size))
	return image
}

func chatText(text string, size float32, c color.Color, style fyne.TextStyle) *canvas.Text {
	label := canvas.NewText(text, c)
	label.TextSize = size
	label.TextStyle = style
	return label
}

func chatSurface(fill, stroke color.Color, radius float32) *canvas.Rectangle {
	surface := canvas.NewRectangle(fill)
	surface.StrokeColor = stroke
	surface.StrokeWidth = 1
	surface.CornerRadius = radius
	return surface
}

// chatChip is a small bordered label, optionally led by an icon.
func chatChip(icon fyne.Resource, text string, foreground, fill, stroke color.Color) fyne.CanvasObject {
	content := container.New(layout.NewCustomPaddedHBoxLayout(4))
	if icon != nil {
		content.Add(chatIcon(icon, 11))
	}
	content.Add(chatText(text, 10, foreground, fyne.TextStyle{Monospace: true}))
	return container.NewStack(chatSurface(fill, stroke, 4), container.New(layout.NewCustomPaddedLayout(2, 2, 6, 6), content))
}

func chatDot(c color.Color, size float32) fyne.CanvasObject {
	return container.NewCenter(container.NewGridWrap(fyne.NewSquareSize(size), canvas.NewCircle(c)))
}

// shorten keeps single-line chrome such as tabs and roster rows from growing
// with a long name.
func shorten(text string, limit int) string {
	chars := []rune(text)
	if len(chars) <= limit {
		return text
	}
	return string(chars[:limit-1]) + "…"
}

// tapSurface is a bordered surface that reacts to a tap anywhere on it. A
// button placed inside it keeps its own tap.
type tapSurface struct {
	widget.BaseWidget
	background *canvas.Rectangle
	content    fyne.CanvasObject
	onTapped   func()
}

func newTapSurface(background *canvas.Rectangle, content fyne.CanvasObject, onTapped func()) *tapSurface {
	surface := &tapSurface{background: background, content: content, onTapped: onTapped}
	surface.ExtendBaseWidget(surface)
	return surface
}

func (s *tapSurface) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(container.NewStack(s.background, s.content))
}

func (s *tapSurface) Tapped(*fyne.PointEvent) {
	if s.onTapped != nil {
		s.onTapped()
	}
}

func (s *tapSurface) Cursor() desktop.Cursor { return desktop.PointerCursor }

// composerTheme lets the message entry blend into the composer surface, which
// draws the border and the focus highlight itself.
type composerTheme struct {
	fyne.Theme
}

func (t composerTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNameInputBackground {
		return color.Transparent
	}
	return t.Theme.Color(name, variant)
}

func (t composerTheme) Size(name fyne.ThemeSizeName) float32 {
	if name == theme.SizeNameInputBorder {
		return 0
	}
	return t.Theme.Size(name)
}
