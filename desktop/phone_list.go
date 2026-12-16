package main

import (
	"fmt"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type phoneEntry struct{ Name, Email, Extension string }
type phoneRecord struct {
	Direction string
	CalleeID  string `json:"callee_id"`
	From      string `json:"caller_extension"`
	To        string `json:"callee_extension"`
	Start     int64  `json:"started_at"`
	Status    int    `json:"sip_status"`
}

func (r phoneRecord) entry(id string) phoneEntry {
	dir, number := "Исходящий", r.To
	if r.Direction == "inbound" || r.Direction == "" && r.CalleeID == id {
		dir, number = "Входящий", r.From
	}
	status := map[int]string{200: "Завершён", 486: "Занято · 486", 480: "Недоступен", 487: "Отменён", 603: "Отклонён", 408: "Без ответа"}[r.Status]
	if status == "" {
		status = fmt.Sprintf("SIP %d", r.Status)
	}
	return phoneEntry{Name: dir, Extension: number, Email: time.Unix(r.Start, 0).Format("02.01  15:04") + "   ·   " + status}
}

type compactPhoneTheme struct{ fyne.Theme }

func (t compactPhoneTheme) Size(n fyne.ThemeSizeName) float32 {
	if n == theme.SizeNameInnerPadding {
		return 4
	}
	if n == theme.SizeNamePadding {
		return 4
	}
	return t.Theme.Size(n)
}

type phoneRow struct {
	widget.BaseWidget
	title, detail *widget.Label
	badge         *fyne.Container
	pick, play    *widget.Button
}

func (r *phoneRow) CreateRenderer() fyne.WidgetRenderer {
	var left obj = container.NewCenter(sized(36, 36, r.badge))
	if r.play != nil {
		left = container.NewCenter(sized(36, 36, r.play))
	}
	content := border(nil, nil, left, container.NewCenter(sized(36, 36, r.pick)), col(r.title, r.detail))
	return widget.NewSimpleRenderer(pad(4, 4, container.NewThemeOverride(content, compactPhoneTheme{fyne.CurrentApp().Settings().Theme()})))
}
func newPhoneRow(voice bool) *phoneRow {
	r := &phoneRow{title: line("", true), detail: line("", false), badge: container.NewStack(), pick: button("", theme.NavigateBackIcon(), nil)}
	r.detail.Importance = widget.LowImportance
	if voice {
		r.play = widget.NewButtonWithIcon("", theme.MediaPlayIcon(), nil)
	}
	r.ExtendBaseWidget(r)
	return r
}
func (p *phonePanel) list(entries []phoneEntry, search bool) obj {
	all := entries
	list := widget.NewList(func() int { return len(entries) }, func() obj { return newPhoneRow(false) }, func(i int, o obj) {
		e := entries[i]
		r := o.(*phoneRow)
		r.title.SetText(one(e.Extension + "   " + e.Name))
		r.detail.SetText(e.Email)
		if search {
			set(r.badge, p.d.peerPhoto(directoryPhotoPath(e.Email), first(e.Name, e.Email), 36))
		} else {
			ic := theme.NavigateNextIcon()
			if e.Name == "Входящий" {
				ic = theme.NavigateBackIcon()
			}
			set(r.badge, container.NewCenter(widget.NewIcon(ic)))
		}
		r.pick.OnTapped = func() { p.selectNumber(e.Extension) }
	})
	list.OnSelected = func(i int) {
		list.UnselectAll()
		if i >= 0 && i < len(entries) {
			p.selectNumber(entries[i].Extension)
		}
	}
	if !search {
		return list
	}
	filter := input("Имя, почта или номер")
	filter.OnChanged = func(q string) {
		entries = nil
		for _, e := range all {
			if strings.Contains(strings.ToLower(e.Name+" "+e.Email+" "+e.Extension), strings.ToLower(strings.TrimSpace(q))) {
				entries = append(entries, e)
			}
		}
		list.Refresh()
		list.ScrollToTop()
	}
	return border(filter, nil, nil, nil, list)
}

func (p *phonePanel) loadBook() {
	p.d.resetPhotos()
	p.contacts = nil
	set(p.book, hint("Загрузка…"))
	work(p.d, func() ([]phoneEntry, error) {
		var data struct{ Entries []phoneEntry }
		err := p.c.get(api+"sip/directory", &data)
		return data.Entries, err
	}, func(rows []phoneEntry) {
		if len(rows) == 0 {
			set(p.book, hint("Нет доступных номеров"))
			return
		}
		p.contacts = make(map[string]string, len(rows))
		for _, r := range rows {
			p.contacts[r.Extension] = r.Email
		}
		set(p.book, p.list(rows, true))
		if p.state.Call != nil && p.state.Call.State == "ringing" {
			p.render()
		}
	}, func(err error) { set(p.book, wrap(err.Error())) })
}

func (p *phonePanel) loadHistory() {
	set(p.history, hint("Загрузка…"))
	work(p.d, func() ([]phoneRecord, error) {
		var data struct{ Calls []phoneRecord }
		err := p.c.get(api+"sip/calls", &data)
		return data.Calls, err
	}, func(rows []phoneRecord) {
		if len(rows) == 0 {
			set(p.history, hint("Звонков пока нет"))
			return
		}
		entries := make([]phoneEntry, len(rows))
		for i, r := range rows {
			entries[i] = r.entry(p.c.ID)
		}
		set(p.history, p.list(entries, false))
	}, func(err error) { set(p.history, wrap(err.Error())) })
}
