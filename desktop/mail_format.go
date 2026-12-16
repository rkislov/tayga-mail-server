package main

import (
	"context"
	"fmt"
	"net/url"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

func (d *desk) closeLetter() {
	d.letterVersion++
	if stop := d.stopLetter; stop != nil {
		d.stopLetter = nil
		stop()
	}
}

func (d *desk) confirmMailLink(raw string) {
	d.confirmWebLink(raw, false)
}

func (d *desk) confirmWebLink(raw string, allowHTTP bool) {
	if d.c == nil || d.c.offline || !webLink(raw, allowHTTP) {
		return
	}
	u, e := url.Parse(raw)
	if e != nil {
		return
	}
	address := wrap(u.String())
	address.Selectable = true
	host := wrap(u.Host)
	host.TextStyle.Bold = true
	details := col(host, sized(414, 100, container.NewVScroll(address)))
	c, req := d.c, d.request
	dialog.ShowCustomConfirm("Открыть ссылку в браузере?", "Открыть", "Отмена", details, func(ok bool) {
		if ok && d.c == c && req == d.request && !c.offline {
			if err := fyne.CurrentApp().OpenURL(u); err != nil {
				d.notice("Не удалось открыть ссылку")
			}
		}
	}, d.w)
}

func (d *desk) showMailLinks(links []mailLinkTarget) {
	items := col()
	box := dialog.NewCustom("Ссылки в письме", "Закрыть", sized(456, 340, container.NewVScroll(items)), d.w)
	for _, link := range links {
		u, err := url.Parse(link.URL)
		if err != nil {
			continue
		}
		name := line(link.Label, true)
		domain := line(u.Host, false)
		domain.Importance = widget.LowImportance
		items.Add(border(nil, nil, nil, button("", theme.NavigateNextIcon(), func() { box.Hide(); d.confirmMailLink(link.URL) }), col(name, domain)))
	}
	box.Show()
}

func (d *desk) mailFiles(m message) {
	items := col()
	list := dialog.NewCustom("Вложения", "Готово", sized(440, 230, container.NewVScroll(items)), d.w)
	for _, f := range m.Attachments {
		actions := row()
		if b := d.attachmentPreview(m.ID, f.ID, f.Filename); b != nil {
			run := b.OnTapped
			b.OnTapped = func() { list.Hide(); run() }
			actions.Add(b)
		}
		actions.Add(button("Сохранить", theme.DownloadIcon(), func() { list.Hide(); d.download(m.ID, f.ID, f.Filename) }))
		items.Add(border(nil, nil, nil, actions, line(first(one(f.Filename), "Вложение"), false)))
	}
	list.Show()
}

func (d *desk) pictureBar(pane *fyne.Container, doc mailDocument, formatted bool) obj {
	if !doc.remote {
		return nil
	}
	if d.c.offline {
		return wrap("Внешние картинки скрыты в автономном режиме")
	}
	c, req := d.c, d.request
	version := d.letterVersion
	active := func() bool { return d.c == c && d.request == req && version == d.letterVersion && !c.offline }
	perm := doc.permission
	note := wrap("Внешние картинки скрыты")
	reload := func() {
		d.closeLetter()
		if formatted {
			d.formattedMail(pane, doc)
		} else {
			d.textMail(pane, doc)
		}
	}
	controls := row()
	start := func(retry bool) {
		if !active() {
			return
		}
		if perm != nil {
			perm.checked = true
		}
		ctx, cancel := context.WithCancel(c.ctx)
		prev := d.stopLetter
		d.stopLetter = func() {
			cancel()
			if prev != nil {
				prev()
			}
		}
		for _, item := range controls.Objects {
			item.(*widget.Button).Disable()
		}
		previous := doc.loaded
		note.SetText("Загрузка картинок…")
		raw := doc.rawHTML
		work(d, func() (*remotePictures, error) { return pictureBatch(ctx, raw, pictureClient(), previous, retry), nil }, func(p *remotePictures) {
			if ctx.Err() != nil || d.request != req || d.c != c {
				return
			}
			doc.loaded = p
			reload()
		}, nil)
	}
	if p := doc.loaded; p != nil {
		controls.Add(button("Скрыть", nil, func() { doc.loaded = nil; reload() }))
		status := fmt.Sprintf("Загружено картинок — %d", len(p.photos))
		if perm != nil && perm.allowed {
			status += " · Отправитель разрешён"
		}
		if p.capped {
			status += ". Достигнут лимит письма"
		} else {
			if p.problem != "" {
				status = fmt.Sprintf("Загружено %d из %d. %s", len(p.photos), len(p.sources), p.problem)
				note.Importance = widget.WarningImportance
				if len(p.sources) > len(p.photos) {
					controls.Add(button("Повторить", theme.ViewRefreshIcon(), func() { start(true) }))
				}
			}
			if p.linkLimit {
				status += ". Достигнут лимит ссылок"
			}
			if p.more {
				controls.Add(action("Ещё", theme.FileImageIcon(), func() { start(false) }))
			}
		}
		note.SetText(status)
		return border(nil, nil, nil, controls, note)
	}
	show := action("Показать картинки", theme.FileImageIcon(), func() {
		msg := col(wrap("Сайты отправителя могут узнать ваш IP-адрес и время открытия."))
		var box dialog.Dialog
		msg.Add(action("Только это письмо", theme.FileImageIcon(), func() { box.Hide(); start(false) }))
		if perm != nil && !perm.allowed {
			msg.Add(widget.NewSeparator())
			msg.Add(wrap(perm.sender))
			msg.Add(wrap("Адрес сохранится на сервере и в веб-почте. Имя отправителя можно подделать."))
			msg.Add(button("Всегда для отправителя", theme.ConfirmIcon(), func() {
				box.Hide()
				if !active() {
					return
				}
				d.change(func() error { return c.setPictureSender(perm.sender, true) }, func() {
					if active() {
						perm.allowed = true
						start(false)
					}
				})
			}))
		}
		box = dialog.NewCustom("Загрузить внешние картинки?", "Отмена", sized(390, 1, msg), d.w)
		box.Show()
	})
	controls.Add(show)
	if perm != nil && !perm.checked {
		show.Disable()
		note.SetText("Проверяю разрешения…")
		work(d, func() (imagePrefs, error) { return c.imagePrefs(c.ctx) }, func(p imagePrefs) {
			if !active() || perm.checked {
				return
			}
			perm.checked = true
			perm.allowed = p.allows(perm.sender)
			if perm.allowed {
				start(false)
			} else {
				show.Enable()
				note.SetText("Внешние картинки скрыты")
			}
		}, func(error) {
			if active() && !perm.checked {
				show.Enable()
				note.SetText("Нет данных о разрешениях. Картинки скрыты")
			}
		})
	}
	return border(nil, nil, nil, controls, note)
}

func (d *desk) formattedMail(pane *fyne.Container, doc mailDocument) {
	d.closeLetter()
	markup := doc.markup
	if doc.loaded != nil {
		if rendered := mailHTML(doc.rawHTML, doc.loaded.sources); rendered != "" {
			markup = rendered
		}
	}
	m := doc.m
	head := pad(9, 5, mailHeadline(m))
	// The header, controls and scrolling boundary belong to the desktop app.
	// A long recipient list must always leave space for the document.
	header := container.NewVScroll(head)
	// Reserve a bounded number of subject rows and keep overflow scrollable.
	width := max(300, pane.Size().Width-24)
	subject := fyne.MeasureText(mailPreview(m.Subject), 19, fyne.TextStyle{Bold: true})
	rows := min(4, int(subject.Width/(width*0.85)))
	header.SetMinSize(fyne.NewSize(1, 105+float32(rows)*26))
	slot := blank(1, 1)
	actions := row()
	if !d.c.offline {
		actions.Add(action("Ответить", theme.MailReplyIcon(), func() { d.compose(replyDraft(m)) }))
	}
	if len(m.Attachments) > 0 {
		actions.Add(button(fmt.Sprintf("Файлы (%d)", len(m.Attachments)), theme.MailAttachmentIcon(), func() { d.mailFiles(m) }))
	}
	actions.Add(stretch())
	actions.Add(button("Текст", nil, func() {
		d.closeLetter()
		d.textMail(pane, doc)
	}))
	top := col(header, widget.NewSeparator())
	if bar := d.pictureBar(pane, doc, true); bar != nil {
		top.Add(bar)
	}
	set(pane, border(top, actions, nil, nil, slot))
	fallback := func() {
		doc.markup = ""
		d.textMail(pane, doc)
	}
	if !d.attachLetter(slot, markup, fallback) {
		fallback()
	}
}
