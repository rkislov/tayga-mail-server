package main

import (
	"encoding/json"
	"errors"
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"net/mail"
	"net/url"
	"strings"
)

// Share tokens, access lists and delegated calendars are session data. Do
// not persist them in the offline GET cache.
func live[T any](c *client, path string) (T, error) {
	var out T
	raw, e := c.authorized("GET", path, nil)
	if e == nil && json.Unmarshal(raw, &out) != nil {
		e = errors.New("Сервер не вернул данные раздела")
	}
	return out, e
}
func recordPath(s string) string {
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/\\") {
		return "_invalid_"
	}
	return url.PathEscape(s)
}
func emailAddress(raw string) (string, error) {
	a, e := mail.ParseAddress(strings.TrimSpace(raw))
	if e != nil {
		return "", errors.New("Проверьте адрес почты")
	}
	return strings.ToLower(a.Address), nil
}
func errorLabel(e error) string {
	switch e {
	case statusError(409), statusError(412):
		return "Объект изменился или имя занято. Обновите список."
	case statusError(400):
		return "Проверьте данные и допустимые значения"
	case statusError(413):
		return "Файл слишком большой"
	case statusError(507):
		return "В хранилище недостаточно места"
	}
	return e.Error()
}
func readPane[T any](d *desk, box *fyne.Container, job func() (T, error), done func(T)) {
	loading := container.NewCenter(hint("Загрузка…"))
	set(box, loading)
	current := func() bool { return len(box.Objects) == 1 && box.Objects[0] == loading }
	work(d, job, func(v T) {
		if current() {
			done(v)
		}
	}, func(e error) {
		if current() {
			set(box, container.NewCenter(sized(200, 1, col(wrap(errorLabel(e)), button("Повторить", theme.ViewRefreshIcon(), func() { readPane(d, box, job, done) })))))
		}
	})
}
func (d *desk) change(job func() error, success func()) {
	busy := dialog.NewCustomWithoutButtons("Сохранение", widget.NewProgressBarInfinite(), d.w)
	busy.Show()
	work(d, func() (bool, error) { return true, job() }, func(bool) { busy.Hide(); success() }, func(e error) { busy.Hide(); d.fail(errors.New(errorLabel(e))) })
}
func (d *desk) confirmChange(question, text string, job func() error, success func()) {
	dialog.ShowCustomConfirm(question, "Подтвердить", "Отмена", sized(390, 1, wrap(text)), func(ok bool) {
		if ok {
			d.change(job, success)
		}
	}, d.w)
}
func (d *desk) editor(name, submit string, form obj, save func(func())) {
	var box dialog.Dialog
	ok := action(submit, theme.ConfirmIcon(), func() { save(box.Hide) })
	content := col(sized(448, 1, form), row(stretch(), button("Отмена", nil, func() { box.Hide() }), ok))
	box = dialog.NewCustomWithoutButtons(name, content, d.w)
	box.Show()
}
func choice(names ...string) *widget.Select {
	s := widget.NewSelect(names, nil)
	s.SetSelectedIndex(0)
	return s
}
func muted(s string) *widget.Label {
	l := line(s, false)
	l.Importance = widget.LowImportance
	return l
}
func option(label string, icon fyne.Resource, cb func()) *widget.Button {
	b := button(label, icon, cb)
	b.Alignment = widget.ButtonAlignLeading
	return b
}

type recordRow struct {
	widget.BaseWidget
	icon            *widget.Icon
	primary, detail *widget.Label
	more            *widget.Button
	listClicks
}

func (r *recordRow) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(pad(4, 4, border(nil, nil, container.NewCenter(r.icon), container.NewCenter(r.more), mailBlock(r.primary, r.detail))))
}

type entryRow struct {
	title, note      string
	icon             fyne.Resource
	selectItem, open func()
	menu             func(fyne.Position)
}

func recordList(entries []entryRow) obj {
	if len(entries) == 0 {
		return container.NewCenter(hint("Список пуст"))
	}
	list := clickableList(func() int { return len(entries) }, func() obj {
		r := &recordRow{icon: widget.NewIcon(theme.DocumentIcon()), primary: line("", true), detail: muted(""), more: button("", theme.NavigateNextIcon(), nil)}
		r.ExtendBaseWidget(r)
		return r
	}, func(i int, o obj) {
		r := o.(*recordRow)
		e := entries[i]
		r.primary.SetText(one(e.title))
		r.detail.SetText(one(e.note))
		r.icon.SetResource(e.icon)
		r.menu = e.menu
		r.more.OnTapped = e.open
		if e.open != nil {
			r.more.Show()
		} else {
			r.more.Hide()
		}
	})
	list.OnSelected = func(i int) {
		if i >= 0 && i < len(entries) && entries[i].selectItem != nil {
			entries[i].selectItem()
		}
	}
	return list
}
func searchable(entries []entryRow) obj {
	field := input("Поиск по списку")
	area := container.NewStack(recordList(entries))
	field.OnChanged = func(q string) {
		var rows []entryRow
		for _, e := range entries {
			if strings.Contains(strings.ToLower(e.title+" "+e.note), strings.ToLower(strings.TrimSpace(q))) {
				rows = append(rows, e)
			}
		}
		set(area, recordList(rows))
	}
	return border(field, nil, nil, nil, area)
}
