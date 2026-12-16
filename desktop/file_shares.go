package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

func (s fileShare) note() string {
	info := fileRole(s.Rights)
	if s.Password {
		info += " · с паролем"
	}
	if !s.Expires.IsZero() {
		info += " · до " + s.Expires.Local().Format("02.01.06 15:04")
	}
	if s.Max > 0 {
		info += fmt.Sprintf(" · %d/%d", s.Downloads, s.Max)
	}
	return info
}
func (p *filePage) link(f filePlace, s fileShare) obj {
	body := col(wrap(s.note()))
	buttons := row()
	if s.Expires.After(time.Now()) && (s.Max <= 0 || s.Downloads < s.Max) && mailHTTPS(s.URL) {
		buttons.Add(button("Копировать", theme.ContentCopyIcon(), func() {
			fyne.CurrentApp().Clipboard().SetContent(s.URL)
			p.d.notice("Ссылка скопирована")
		}))
	} else {
		body.Add(muted("Ссылка недоступна"))
	}
	if s.Inherited {
		body.Add(muted("Из папки " + s.Path))
	} else {
		buttons.Add(button("Отозвать", theme.CancelIcon(), func() {
			p.d.confirmChange("Отключить ссылку?", s.Path+"\n"+s.note()+"\nСсылка перестанет открываться у всех получателей.", func() error {
				return p.c.call("DELETE", f.endpoint("/shares/"+recordPath(s.ID), ""), nil, nil)
			}, p.refresh)
		}))
	}
	body.Add(buttons)
	return body
}
func (p *filePage) grant(f filePlace, name string, a fileItem) {
	email := input("Почта коллеги")
	email.SetText(a.Email)
	if a.Email != "" {
		email.Disable()
	}
	role := choice("Чтение", "Изменение")
	if a.Rights == "write" {
		role.SetSelectedIndex(1)
	}
	p.d.editor("Доступ к объекту", "Сохранить", col(wrap(name), email, role), func(close func()) {
		address, err := emailAddress(email.Text)
		if err != nil {
			p.d.fail(err)
			return
		}
		rights := []string{"read", "write"}[role.SelectedIndex()]
		p.d.confirmChange("Изменить доступ?", name+"\n"+address+" · "+fileRole(rights), func() error {
			return p.c.call("POST", f.endpoint("/access", ""), map[string]string{"email": address, "path": name, "rights": rights}, nil)
		}, func() { close(); p.card(f, name) })
	})
}
func (p *filePage) createLink(f filePlace, card fileCard) {
	roles := []string{"Чтение", "Изменение"}
	if card.Dir {
		roles = append(roles, "Только приём файлов")
	}
	role := choice(roles...)
	password := secret("Пароль по желанию")
	hours := input("Часы")
	hours.SetText("168")
	downloads := input("Без ограничений")
	role.OnChanged = func(string) {
		if role.SelectedIndex() == 2 {
			downloads.SetText("")
			downloads.Disable()
		} else {
			downloads.Enable()
		}
	}
	form := col(wrap(card.Path), role, password, widget.NewLabel("Срок в часах · от 1 до 8760"), hours, widget.NewLabel("Лимит скачиваний"), downloads)
	p.d.editor("Публичная ссылка", "Создать", form, func(close func()) {
		ttl, e := strconv.Atoi(hours.Text)
		n, err := strconv.Atoi(first(downloads.Text, "0"))
		if err != nil || n < 0 || e != nil || ttl < 1 || ttl > 8760 || len(password.Text) > 256 {
			p.d.fail(errors.New("Проверьте срок, лимит скачиваний и длину пароля"))
			return
		}
		rights := []string{"read", "write", "upload"}[role.SelectedIndex()]
		data := map[string]any{"path": card.Path, "ttl_hours": ttl, "max_downloads": n, "password": password.Text, "rights": rights}
		desc := fmt.Sprintf("%s\n%s · %d ч.\nЛюбой получатель ссылки", card.Path, role.Selected, ttl)
		if password.Text != "" {
			desc += " и пароля"
		}
		desc += " получит выбранные права."
		p.d.confirmChange("Создать публичную ссылку?", strings.TrimSpace(desc), func() error {
			return p.c.call("POST", f.endpoint("/shares", ""), data, nil)
		}, func() { password.SetText(""); close(); p.card(f, card.Path) })
	})
}
