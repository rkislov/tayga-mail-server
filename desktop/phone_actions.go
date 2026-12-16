package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"regexp"
	"runtime"
	"strings"
)

func (p *phonePanel) inCall() bool { return p.state.Call != nil && p.state.Call.State != "ended" }
func (p *phonePanel) selectNumber(number string) {
	if p.inCall() {
		p.transfer(number)
		return
	}
	p.number.SetText(number)
	if p.state.Session == "" {
		p.d.notice("Номер выбран. Для набора включите телефон.")
	} else {
		p.d.notice("")
	}
}
func (p *phonePanel) dial() {
	if p.state.Session == "" || p.inCall() || p.busy {
		return
	}
	number := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(p.number.Text))
	if len(number) > 25 || !phoneNumber.MatchString(number) {
		p.problem = "Введите номер из цифр с необязательным + или * в начале"
		p.render()
		return
	}
	p.d.notice("")
	p.run(phoneRequest{Action: "dial", Number: number})
}
func (p *phonePanel) mute() {
	if !p.busy && p.media != nil {
		m := p.media
		m.muted.Store(!m.muted.Load())
		p.render()
	}
}

var internalNumber = regexp.MustCompile("^[0-9]{2,8}$")

func (p *phonePanel) transfer(initial string) {
	s := p.state
	c := s.Call
	if p.busy || c == nil || c.State != "active" || s.Waiting != nil || !internalNumber.MatchString(c.Number) {
		p.d.notice("Перевод доступен при одном активном внутреннем разговоре.")
		return
	}
	if !s.Transfer {
		p.d.notice("Для перевода требуется обновление сервера телефонии.")
		return
	}
	n := input("Добавочный номер")
	n.SetText(initial)
	submit := action("Перевести", theme.NavigateNextIcon(), nil)
	msg := wrap("После перевода вы выйдете из разговора до ответа получателя.")
	var box dialog.Dialog
	submit.OnTapped = func() {
		target := strings.TrimSpace(n.Text)
		if !internalNumber.MatchString(target) || target == c.Number || target == s.Extension {
			msg.SetText("Укажите другой добавочный из 2–8 цифр.")
			return
		}
		box.Hide()
		now := p.state
		if p.d.phone != p || p.busy || now.Session != s.Session || now.Call == nil || now.Call.ID != c.ID || now.Call.Number != c.Number || now.Call.State != "active" || now.Waiting != nil {
			p.d.notice("Разговор изменился. Проверьте линию.")
			return
		}
		p.run(phoneRequest{Action: "transfer", Number: target, CallID: c.ID})
	}
	box = dialog.NewCustom("Перевод звонка · "+c.Number, "Отмена", sized(380, 1, col(msg, n, submit)), p.d.w)
	box.Show()
	p.d.w.Canvas().Focus(n)
}

func (p *phonePanel) shortcuts() obj {
	grid := container.NewGridWithColumns(2)
	mod := "Ctrl Shift "
	if runtime.GOOS == "darwin" {
		mod = "⌘ ⇧ "
	}
	for _, entry := range []struct {
		key    fyne.KeyName
		label  string
		action func()
	}{
		{fyne.KeyD, "Номер", func() {
			if !p.inCall() && p.state.Available {
				p.d.w.Canvas().Focus(p.number)
			}
		}},
		{fyne.KeyA, "Ответить", func() {
			if c := p.state.Call; c != nil && c.Direction == "inbound" && c.State == "ringing" {
				p.run(phoneRequest{Action: "answer", CallID: c.ID})
			}
		}},
		{fyne.KeyM, "Микрофон", p.mute},
		{fyne.KeyT, "Перевести", func() { p.transfer("") }},
		{fyne.KeyR, "Обновить", func() { p.loadBook(); p.loadHistory(); p.loadVoices() }},
		{fyne.KeyE, "Завершить", func() {
			if p.inCall() {
				p.run(phoneRequest{Action: "hangup", CallID: p.state.Call.ID})
			}
		}},
	} {
		sc := &desktop.CustomShortcut{KeyName: entry.key, Modifier: fyne.KeyModifierShortcutDefault | fyne.KeyModifierShift}
		p.shortcutsList = append(p.shortcutsList, sc)
		p.d.w.Canvas().AddShortcut(sc, func(fyne.Shortcut) {
			if p.d.phone == p && !p.busy && p.d.w.Canvas().Overlays().Top() == nil {
				entry.action()
			}
		})
		grid.Add(row(txt(mod+string(entry.key), 13, emerald700, true), hint(entry.label)))
	}
	return col(widget.NewSeparator(), txt("Горячие клавиши", 15, slate900, true), grid)
}
