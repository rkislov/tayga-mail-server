package main

import (
	"embed"
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"image/color"
	"strings"
)

//go:embed assets/*
var assets embed.FS

func asset(name string) fyne.Resource {
	b, _ := assets.ReadFile("assets/" + name)
	return fyne.NewStaticResource(name, b)
}

type desktopTheme struct{ fyne.Theme }

func (t desktopTheme) Color(n fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	switch n {
	case theme.ColorNameBackground:
		return slate100
	case theme.ColorNameForeground:
		return slate900
	case theme.ColorNamePrimary, theme.ColorNameHyperlink:
		return emerald700
	case theme.ColorNameButton:
		return slate100
	case theme.ColorNameInputBackground:
		return slate50
	case theme.ColorNameInputBorder, theme.ColorNameSeparator:
		return slate200
	case theme.ColorNamePlaceHolder, theme.ColorNameDisabled:
		return slate500
	case theme.ColorNameSelection:
		return emerald100
	case theme.ColorNameHover:
		return color.NRGBA{16, 120, 90, 19}
	case theme.ColorNameFocus:
		return color.NRGBA{16, 120, 90, 60}
	}
	return t.Theme.Color(n, theme.VariantLight)
}
func (t desktopTheme) Size(n fyne.ThemeSizeName) float32 {
	switch n {
	case theme.SizeNameSplitThickness:
		return 8
	case theme.SizeNamePadding:
		return 2 * spacing
	case theme.SizeNameInputRadius, theme.SizeNameSelectionRadius:
		return 10
	case theme.SizeNameInnerPadding:
		return 9
	case theme.SizeNameText:
		return 14
	}
	return t.Theme.Size(n)
}

type obj = fyne.CanvasObject

var col = container.NewVBox
var row = container.NewHBox
var border = container.NewBorder
var stretch = layout.NewSpacer

func pad(x, y float32, o obj) obj { return container.New(layout.NewCustomPaddedLayout(y, y, x, x), o) }
func blank(w, h float32) obj {
	r := canvas.NewRectangle(color.Transparent)
	r.SetMinSize(fyne.NewSize(w, h))
	return r
}
func sized(w, h float32, o obj) obj { return container.NewStack(blank(w, h), o) }
func tile(o obj) obj {
	r := canvas.NewRectangle(color.White)
	r.CornerRadius = rounded
	r.Shadow = canvas.Shadow{Color: color.NRGBA{15, 23, 42, 26}, BlurRadius: 7, Spread: -1, Offset: fyne.NewPos(0, 4), Variant: canvas.BoxShadow}
	return pad(4, 5, container.NewStack(r, pad(16, 16, o)))
}
func txt(s string, size float32, clr color.Color, bold bool) *canvas.Text {
	x := canvas.NewText(s, clr)
	x.TextSize = size
	x.TextStyle.Bold = bold
	return x
}
func title(s string) obj { return txt(s, 21, slate900, true) }
func hint(s string) obj  { return txt(s, 13, slate500, false) }
func line(s string, bold bool) *widget.Label {
	l := widget.NewLabelWithStyle(s, fyne.TextAlignLeading, fyne.TextStyle{Bold: bold})
	l.Truncation = fyne.TextTruncateEllipsis
	return l
}
func wrap(s string) *widget.Label {
	l := widget.NewLabel(s)
	l.Wrapping = fyne.TextWrapWord
	return l
}
func button(s string, ic fyne.Resource, cb func()) *widget.Button {
	b := widget.NewButtonWithIcon(s, ic, cb)
	b.Importance = widget.LowImportance
	return b
}
func action(s string, ic fyne.Resource, cb func()) *widget.Button {
	b := button(s, ic, cb)
	b.Importance = widget.HighImportance
	return b
}

// Keep the capsule local to send actions. The button retains its native
// keyboard focus, disabled state and existing submission handler.
type sendTheme struct{ fyne.Theme }

func (t sendTheme) Size(n fyne.ThemeSizeName) float32 {
	switch n {
	case theme.SizeNameButtonRadius:
		return 21
	case theme.SizeNameInnerPadding:
		return 11
	}
	return t.Theme.Size(n)
}

func sendControl(b *widget.Button) obj {
	return container.NewCenter(container.NewThemeOverride(b, sendTheme{fyne.CurrentApp().Settings().Theme()}))
}

func input(hint string) *widget.Entry { e := widget.NewEntry(); e.SetPlaceHolder(hint); return e }
func secret(hint string) *widget.Entry {
	e := widget.NewPasswordEntry()
	e.SetPlaceHolder(hint)
	return e
}
func logo() obj {
	i := canvas.NewImageFromResource(asset("tayga.png"))
	i.FillMode = canvas.ImageFillContain
	return row(sized(38, 38, i), container.NewCenter(txt("Тайга", 24, teal900, true)))
}
func one(s string) string { return strings.Join(strings.Fields(s), " ") }
func first(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
func set(box *fyne.Container, o obj) { box.Objects = []obj{o}; box.Refresh() }

var chatIcon = theme.NewThemedResource(fyne.NewStaticResource("chat.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M5 3h14a3 3 0 0 1 3 3v10a3 3 0 0 1-3 3H9l-6 4v-5a3 3 0 0 1-1-2V6a3 3 0 0 1 3-3Z"/></svg>`)))
