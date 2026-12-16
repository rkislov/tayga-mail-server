package main

import (
	"errors"
	"net/mail"
	"net/url"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type chatPrefs struct{ Status, Push string }

func (c *client) chatPrefs() (chatPrefs, error) {
	var status struct{ Status string }
	var me struct {
		Notify struct{ Push string } `json:"notify_props"`
	}
	if e := c.get(mm+"users/me/status", &status); e != nil {
		return chatPrefs{}, e
	}
	e := c.get(mm+"users/me", &me)
	return chatPrefs{status.Status, me.Notify.Push}, e
}
func (d *desk) preference(label, path, key, selected string, choices [][2]string) obj {
	c := d.c
	names := make([]string, len(choices))
	values := map[string]string{}
	for i, pair := range choices {
		names[i] = pair[1]
		values[pair[1]] = pair[0]
	}
	menu := widget.NewSelect(names, nil)
	for _, pair := range choices {
		if pair[0] == selected {
			menu.SetSelected(pair[1])
		}
	}
	previous := menu.Selected
	menu.OnChanged = func(name string) {
		if previous == name {
			return
		}
		menu.Disable()
		work(d, func() (bool, error) {
			return true, c.call("PUT", mm+"users/me/"+path, map[string]string{key: values[name]}, nil)
		}, func(_ bool) {
			previous = name
			menu.Enable()
			d.notice("Настройки чатов сохранены на сервере")
		}, func(e error) { menu.SetSelected(previous); menu.Enable(); d.fail(e) })
	}
	return col(line(label, false), menu)
}
func (d *desk) chatSettings() obj {
	c := d.c
	controls := container.NewStack(hint("Загружаем настройки…"))
	work(d, c.chatPrefs, func(p chatPrefs) {
		status := d.preference("Статус", "status", "status", p.Status, [][2]string{{"online", "В сети"}, {"away", "Отошёл"}, {"dnd", "Не беспокоить"}, {"offline", "Не в сети"}})
		push := d.preference("Уведомления на телефоне", "notify_props", "push", p.Push, [][2]string{{"all", "Все сообщения"}, {"mention", "Только упоминания"}, {"none", "Выключены"}})
		set(controls, container.NewGridWithColumns(2, status, push))
	}, func(e error) { set(controls, wrap(e.Error())) })
	return tile(col(title("Чаты"), controls))
}

func (c *client) direct(me, address string) (channel, error) {
	var peer person
	var ch channel
	a, e := mail.ParseAddress(strings.TrimSpace(address))
	if e != nil {
		return ch, errors.New("Укажите почту коллеги")
	}
	if e = c.get(mm+"users/email/"+url.PathEscape(a.Address), &peer); e != nil {
		return ch, e
	}
	if peer.ID == "" {
		return ch, errors.New("Коллега не найден")
	}
	if e = c.call("POST", mm+"channels/direct", []string{me, peer.ID}, &ch); e != nil {
		return ch, e
	}
	if ch.ID == "" {
		return ch, errors.New("Сервер не вернул идентификатор чата")
	}
	ch.Display = peer.name()
	if me == peer.ID {
		ch.Display = "Избранное"
	}
	return ch, nil
}

func (d *desk) newChat(panel *fyne.Container, me string, opened func(channel)) {
	d.request++
	rev := d.request
	c := d.c
	address := input("Почта коллеги")
	open := action("Открыть чат", chatIcon, nil)
	open.OnTapped = func() {
		if open.Disabled() || rev != d.request || c.ctx.Err() != nil {
			return
		}
		email := address.Text
		open.Disable()
		address.Disable()
		work(d, func() (channel, error) { return c.direct(me, email) }, func(ch channel) {
			if rev == d.request {
				opened(ch)
			}
		}, func(e error) {
			if rev == d.request {
				address.Enable()
				open.Enable()
				d.fail(e)
			}
		})
	}
	address.OnSubmitted = func(string) { open.OnTapped() }
	set(panel, container.NewCenter(sized(300, 1, col(title("Личный чат"), address, open, button("К списку чатов", theme.NavigateBackIcon(), d.chat)))))
	d.w.Canvas().Focus(address)
}
