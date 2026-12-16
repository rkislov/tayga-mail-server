package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type senderPermission struct {
	sender           string
	checked, allowed bool
}

func newSenderPermission(doc mailDocument, role string) *senderPermission {
	if !doc.remote || role == "junk" || role == "spam" || role == "trash" {
		return nil
	}
	sender := pictureSender(doc.m)
	if sender == "" {
		return nil
	}
	return &senderPermission{sender: sender}
}

const imagePrefsAPI = api + "mail/image-preferences"

type imagePrefs struct {
	Mode    string   `json:"mode"`
	Senders []string `json:"senders"`
}

// Only the mailbox in From can be allowed. Reply-To, a display name,
// or a second conflicting sender cannot grant permission.
func pictureSender(m message) string {
	a, err := emailAddress(m.From)
	if err != nil || (m.Sender != "" && !strings.EqualFold(a, m.Sender)) {
		return ""
	}
	return a
}

func (p imagePrefs) allows(sender string) bool {
	return sender != "" && slices.Contains(p.Senders, sender)
}

// The web client's global "always" setting is preserved on writes, but it
// does not substitute for a sender exception on this device.
func (c *client) imagePrefs(ctx context.Context) (imagePrefs, error) {
	if c.offline {
		return imagePrefs{}, noCache
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	b, err := c.authorizedContext(ctx, "GET", imagePrefsAPI, nil)
	if err != nil {
		return imagePrefs{}, err
	}
	var p imagePrefs
	if json.Unmarshal(b, &p) != nil || (p.Mode != "block" && p.Mode != "always") || p.Senders == nil || len(p.Senders) > 200 {
		return imagePrefs{}, errors.New("Не удалось проверить разрешения для картинок")
	}
	return p, nil
}

func (c *client) setPictureSender(sender string, allow bool) error {
	address, err := emailAddress(sender)
	if err != nil || address != sender {
		return errors.New("Проверьте адрес отправителя")
	}
	// The API replaces the whole list. Read it again at the time of the
	// change, even if the user opened the settings panel some time ago.
	c.imageMu.Lock()
	defer c.imageMu.Unlock()
	p, err := c.imagePrefs(c.ctx)
	if err != nil {
		return err
	}
	if p.allows(sender) == allow {
		return nil
	}
	if allow {
		if len(p.Senders) >= 200 {
			return errors.New("В списке уже 200 адресов. Уберите один из них.")
		}
		p.Senders = append(p.Senders, sender)
	} else {
		p.Senders = slices.DeleteFunc(p.Senders, func(a string) bool { return a == sender })
	}
	var saved imagePrefs
	if err = c.call("PUT", imagePrefsAPI, p, &saved); err != nil {
		return err
	}
	if saved.Mode != p.Mode || !slices.Equal(saved.Senders, p.Senders) {
		return errors.New("Список на сервере изменился. Обновите разрешения.")
	}
	return nil
}

func (d *desk) imageSettings() obj {
	c := d.c
	area := container.NewStack()
	var refresh func()
	refresh = func() {
		readPane(d, area, func() (imagePrefs, error) { return c.imagePrefs(c.ctx) }, func(p imagePrefs) {
			query := input("Поиск по адресу")
			count := muted("")
			var visible []string
			list := widget.NewList(func() int { return len(visible) }, func() obj {
				return border(nil, nil, nil, button("Убрать", theme.ContentRemoveIcon(), nil), line("", false))
			}, func(i int, o obj) {
				if i < 0 || i >= len(visible) {
					return
				}
				addr := visible[i]
				for _, child := range o.(*fyne.Container).Objects {
					switch w := child.(type) {
					case *widget.Label:
						w.SetText(addr)
					case *widget.Button:
						w.OnTapped = func() {
							d.confirmChange("Убрать разрешение?", addr+"\nИзменение сохранится на сервере.", func() error { return c.setPictureSender(addr, false) }, refresh)
						}
					}
				}
			})
			query.OnChanged = func(q string) {
				visible = nil
				for _, s := range p.Senders {
					if strings.Contains(s, strings.ToLower(strings.TrimSpace(q))) {
						visible = append(visible, s)
					}
				}
				count.SetText(fmt.Sprintf("Показано %d из %d", len(visible), len(p.Senders)))
				list.Refresh()
			}
			query.OnChanged("")
			content := col()
			if p.Mode == "always" {
				content.Add(wrap("В веб-почте включены все изображения. Здесь автоматически загружаются только картинки от разрешённых отправителей."))
			}
			if len(p.Senders) == 0 {
				content.Add(hint("Разрешённых отправителей пока нет"))
			} else {
				content.Add(border(nil, nil, nil, count, query))
				content.Add(sized(1, float32(min(len(p.Senders), 4)*48), list))
			}
			set(area, content)
		})
	}
	update := button("Обновить", theme.ViewRefreshIcon(), refresh)
	if c.offline {
		update.Disable()
		set(area, hint("Для просмотра разрешений подключитесь к серверу"))
	} else {
		refresh()
	}
	return tile(col(border(nil, nil, nil, update, title("Картинки в письмах")), wrap("Список общий с веб-почтой. Чтобы добавить адрес, откройте письмо и выберите «Показать картинки» → «Всегда для отправителя»."), area))
}
