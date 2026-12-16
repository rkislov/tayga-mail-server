package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// The hint lives in the Fyne surface next to the rail. A popup overlay would
// temporarily hide the native letter whenever the pointer crosses the rail.
type railButton struct {
	widget.Button
	showHint func(bool)
}

func (b *railButton) MouseIn(e *desktop.MouseEvent) { b.Button.MouseIn(e); b.showHint(true) }
func (b *railButton) MouseOut()                     { b.Button.MouseOut(); b.showHint(false) }
func (b *railButton) FocusGained()                  { b.Button.FocusGained(); b.showHint(true) }
func (b *railButton) FocusLost()                    { b.Button.FocusLost(); b.showHint(false) }
func (b *railButton) Tapped(e *fyne.PointEvent)     { b.showHint(false); b.Button.Tapped(e) }

type railTheme struct{ fyne.Theme }

func (t railTheme) Size(n fyne.ThemeSizeName) float32 {
	if n == theme.SizeNameInnerPadding {
		return 6
	}
	if n == theme.SizeNamePadding {
		return 4
	}
	if n == theme.SizeNameInlineIcon {
		return 23
	}
	if n == theme.SizeNameSelectionRadius {
		return 14
	}
	return t.Theme.Size(n)
}

func (d *desk) navigation(section string) (obj, obj) {
	hints := container.NewWithoutLayout()
	item := func(name string, icon fyne.Resource, tap func()) *railButton {
		b := &railButton{}
		b.Icon = icon
		b.Importance = widget.LowImportance
		if name == section {
			b.Importance = widget.HighImportance
		}
		b.OnTapped = tap
		b.ExtendBaseWidget(b)
		bg := canvas.NewRectangle(slate900)
		bg.CornerRadius = 8
		tip := container.NewStack(bg, pad(11, 7, txt(name, 13, slate50, true)))
		tip.Resize(tip.MinSize())
		tip.Hide()
		hints.Add(tip)
		b.showHint = func(show bool) {
			if !show {
				tip.Hide()
				return
			}
			pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(b)
			tip.Move(fyne.NewPos(pos.X+b.Size().Width+12, pos.Y+(b.Size().Height-tip.Size().Height)/2))
			tip.Show()
		}
		return b
	}
	mail := item("Почта", envelopeIcon, d.navigate(d.mail))
	chat := item("Чаты", chatIcon, d.navigate(d.chat))
	boards := item("Доски", theme.GridIcon(), d.navigate(func() { d.products("boards") }))
	books := item("Плейбуки", theme.ContentPasteIcon(), d.navigate(func() { d.products("playbooks") }))
	files := item("Файлы", theme.FolderOpenIcon(), d.navigate(d.files))
	calendar := item("Календарь", theme.CalendarIcon(), d.navigate(d.calendar))
	video := item("Встречи", theme.MediaVideoIcon(), d.navigate(d.meetings))
	phone := item("Телефон", phoneIcon, d.navigate(d.telephone))
	settings := item("Настройки", theme.SettingsIcon(), d.navigate(d.settings))
	lock := item("Заблокировать", lockIcon, d.lock)
	compose := item("Новое письмо", theme.ContentAddIcon(), d.navigate(func() {
		if d.draft == nil {
			d.compose(draft{})
		}
	}))
	compose.Importance = widget.MediumImportance
	if !d.me.Features["mattermost"] {
		chat.Disable()
	}
	if d.c.offline {
		compose.Disable()
		video.Disable()
	}
	mark := canvas.NewImageFromResource(asset("tayga.png"))
	mark.FillMode = canvas.ImageFillContain
	top := col(container.NewCenter(sized(34, 34, mark)), blank(1, 4), compose, widget.NewSeparator(), mail, chat, boards, books, calendar, files, video, phone)
	profile := item("Профиль и настройки", nil, d.navigate(d.settings))
	bottom := col(settings, lock, widget.NewSeparator(), container.NewStack(d.portrait(40), profile))
	bg := canvas.NewRectangle(slate50)
	bg.CornerRadius = 20
	rail := border(nil, bottom, nil, nil, container.NewVScroll(top))
	return pad(3, 5, container.NewStack(bg, pad(8, 12, sized(44, 1, container.NewThemeOverride(rail, railTheme{fyne.CurrentApp().Settings().Theme()}))))), hints
}

var envelopeIcon = theme.NewThemedResource(fyne.NewStaticResource("envelope.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M4 4h16a2 2 0 0 1 2 2v.6l-10 6-10-6V6a2 2 0 0 1 2-2ZM2 9l10 6 10-6v9a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2Z"/></svg>`)))
var lockIcon = theme.NewThemedResource(fyne.NewStaticResource("vault.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill-rule="evenodd" d="M7 10V7a5 5 0 0 1 10 0v3h1a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2v-8a2 2 0 0 1 2-2h1Zm2 0h6V7a3 3 0 0 0-6 0Zm2 4v4h2v-4Z"/></svg>`)))
