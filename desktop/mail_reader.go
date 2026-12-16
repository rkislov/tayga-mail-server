package main

import (
	"image"
	"net/mail"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// In message rows the surrounding card already provides the outside margins.
// Keep the field and toolbar targets at their normal desktop size.
type mailTheme struct{ fyne.Theme }

func (t mailTheme) Size(n fyne.ThemeSizeName) float32 {
	switch n {
	case theme.SizeNameInnerPadding:
		return 1
	case theme.SizeNameCaptionText:
		return 13
	case theme.SizeNameSubHeadingText:
		return 19
	}
	return t.Theme.Size(n)
}

func mailBlock(parts ...obj) obj {
	return container.NewThemeOverride(container.New(layout.NewCustomPaddedVBoxLayout(3), parts...), mailTheme{fyne.CurrentApp().Settings().Theme()})
}

func mailDate(m message, full bool) string {
	t, err := time.Parse(time.RFC3339, m.Internal)
	if err != nil {
		t, err = mail.ParseDate(m.Date)
	}
	if err != nil {
		return ""
	}
	if full {
		return t.Local().Format("02.01.2006   15:04")
	}
	return t.Local().Format("02.01  15:04")
}

type mailRow struct {
	listClicks
	widget.BaseWidget
	from, subject, preview *widget.Label
	flag                   *widget.Icon
	when                   *canvas.Text
}

func newMailRow() fyne.CanvasObject {
	r := &mailRow{flag: widget.NewIcon(mailFlagIcon), from: line("", true), subject: line("", false), preview: line("", false), when: txt("", 12, slate500, false)}
	r.preview.Importance = widget.LowImportance
	r.preview.SizeName = theme.SizeNameCaptionText
	r.ExtendBaseWidget(r)
	return r
}
func (r *mailRow) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(pad(9, 8, mailBlock(border(nil, nil, nil, container.NewCenter(row(r.flag, r.when)), r.from), r.subject, r.preview)))
}
func (r *mailRow) apply(m message, sent bool) {
	from := display(m.From)
	if sent {
		from = display(m.To)
	}
	from = first(mailPreview(from), "Без имени")
	if !m.Seen {
		from = "●  " + from
	}
	r.when.Text = mailDate(m, false)
	if m.flagged() {
		r.flag.Show()
		r.when.Color = emerald700
	} else {
		r.flag.Hide()
		r.when.Color = slate500
	}
	r.when.Refresh()
	r.subject.TextStyle.Bold = !m.Seen
	r.from.SetText(from)
	r.subject.SetText(first(mailPreview(m.Subject), "Без темы"))
	r.preview.SetText(mailPreview(m.Snippet))
	r.Refresh()
}
func mailList(rows func() []message, sent bool, menu ...func(int, fyne.Position)) *widget.List {
	return clickableList(func() int { return len(rows()) }, newMailRow, func(i int, o obj) {
		r := o.(*mailRow)
		r.apply(rows()[i], sent)
		if len(menu) > 0 {
			r.menu = func(pos fyne.Position) { menu[0](i, pos) }
		}
	})
}

// Parse MIME alternatives and embedded images on the existing request worker.
// No decoded content is written to the filesystem or fetched from senders.
type mailDocument struct {
	m            message
	body, alt    string
	html, remote bool
	images       []image.Image
	markup       string
	rawHTML      string
	loaded       *remotePictures
	permission   *senderPermission
	links        []mailLinkTarget
}

func prepareMail(m message) mailDocument {
	mainText, alt, mainHTML := mailVersions(m)
	doc := mailDocument{body: mainText, alt: alt, html: mainHTML}
	if m.HTML != "" {
		doc.remote = hasRemoteMailImages(m.HTML)
		doc.images = embeddedMailImages(m.HTML)
		doc.links = mailLinks(m.HTML)
		if nativeMailHTML {
			doc.markup = mailHTML(m.HTML, nil)
			if doc.remote && doc.markup == "" && mainText == "Без текста" {
				doc.markup = mailHTML("<p>В этом письме только внешние изображения. Для просмотра нажмите «Показать картинки».</p>", nil)
			}
		}
		if doc.remote {
			doc.rawHTML = m.HTML
		}
	}
	m.HTML, m.Text = "", ""
	doc.m = m
	return doc
}

func addressLine(raw string) string {
	list, err := mail.ParseAddressList(raw)
	if err != nil {
		return one(raw)
	}
	visible := make([]string, 0, len(list))
	for _, a := range list {
		name := one(a.Name)
		if name == "" || name == a.Address {
			visible = append(visible, a.Address)
		} else {
			visible = append(visible, name+"  <"+a.Address+">")
		}
	}
	return strings.Join(visible, ", ")
}

func mailHeadline(m message) obj {
	subj := wrap(first(mailPreview(m.Subject), "Без темы"))
	subj.Selectable = true
	subj.TextStyle.Bold = true
	subj.SizeName = theme.SizeNameSubHeadingText
	sender := wrap("От   " + first(addressLine(m.From), m.Sender, "Без имени"))
	sender.Selectable = true
	to := wrap("Кому   " + addressLine(m.To))
	to.Selectable = true
	to.SizeName = theme.SizeNameCaptionText
	to.Importance = widget.LowImportance
	if m.To == "" {
		to.Hide()
	}
	stamp := hint(mailDate(m, true))
	return mailBlock(subj, blank(1, 4), border(nil, nil, nil, container.NewCenter(stamp), sender), to)
}

func (d *desk) showMail(pane *fyne.Container, doc mailDocument) {
	d.closeLetter()
	if doc.markup != "" && canFormatMail(d.w) {
		d.formattedMail(pane, doc)
		return
	}
	d.textMail(pane, doc)
}

func (d *desk) textMail(pane *fyne.Container, doc mailDocument) {
	m := doc.m
	text := wrap(doc.body)
	text.Selectable = true
	content := col(pad(9, 7, mailHeadline(m)), widget.NewSeparator())
	images := doc.images
	if doc.loaded != nil {
		images = append(images, doc.loaded.photos...)
	}
	content.Add(text)
	for _, im := range images {
		pic := canvas.NewImageFromImage(im)
		pic.FillMode = canvas.ImageFillContain
		size := im.Bounds().Size()
		h := min(float32(size.Y), float32(360), float32(480*size.Y)/float32(size.X))
		content.Add(pad(9, 0, sized(1, h, pic)))
	}
	for _, file := range m.Attachments {
		name := one(file.Filename)
		var preview obj
		if b := d.attachmentPreview(m.ID, file.ID, name); b != nil {
			preview = b
		}
		content.Add(border(nil, nil, button("", theme.MailAttachmentIcon(), func() { d.download(m.ID, file.ID, file.Filename) }), preview, line(first(name, "Вложение"), false)))
	}
	scroll := container.NewVScroll(content)
	actions := row()
	if !d.c.offline {
		actions.Add(action("Ответить", theme.MailReplyIcon(), func() { d.compose(replyDraft(m)) }))
	}
	if len(doc.links) > 0 && d.w != nil && !d.c.offline {
		actions.Add(button("Ссылки", nil, func() { d.showMailLinks(doc.links) }))
	}
	if doc.markup != "" && canFormatMail(d.w) {
		actions.Add(button("С оформлением", nil, func() { d.formattedMail(pane, doc) }))
	}
	if doc.alt != "" {
		actions.Add(stretch())
		toggle := button("", theme.ViewRefreshIcon(), nil)
		showingMain := true
		label := func() {
			if showingMain == doc.html {
				toggle.SetText("Текстовая версия")
			} else {
				toggle.SetText("Текст из HTML")
			}
		}
		label()
		toggle.OnTapped = func() {
			showingMain = !showingMain
			if showingMain {
				text.SetText(doc.body)
			} else {
				text.SetText(doc.alt)
			}
			label()
			scroll.ScrollToTop()
		}
		actions.Add(toggle)
	}
	if len(actions.Objects) == 0 {
		actions.Hide()
	}
	set(pane, border(d.pictureBar(pane, doc, false), actions, nil, nil, scroll))
}
