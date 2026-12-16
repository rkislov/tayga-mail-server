package main

import (
	"context"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type keypadTheme struct{ fyne.Theme }

func (t keypadTheme) Size(n fyne.ThemeSizeName) float32 {
	if n == theme.SizeNameText {
		return 22
	}
	if n == theme.SizeNameInnerPadding {
		return 11
	}
	if n == theme.SizeNameSelectionRadius {
		return 15
	}
	return t.Theme.Size(n)
}

func phoneKeys(tap func(string), disabled bool) obj {
	grid := container.NewGridWithColumns(3)
	for _, key := range "123456789*0#" {
		b := widget.NewButton(string(key), func() { tap(string(key)) })
		if disabled {
			b.Disable()
		}
		grid.Add(b)
	}
	return container.NewThemeOverride(grid, keypadTheme{fyne.CurrentApp().Settings().Theme()})
}

func (p *phonePanel) edit(key string) {
	if p.busy {
		return
	}
	value := []rune(p.number.Text)
	switch key {
	case "back":
		if len(value) > 0 {
			value = value[:len(value)-1]
		}
	case "clear":
		value = nil
	case "#":
		p.d.notice("Решётка доступна в голосовом меню во время исходящего звонка.")
		return
	default:
		if len(value) >= 25 || (key == "+" || key == "*") && len(value) > 0 {
			return
		}
		value = append(value, []rune(key)...)
	}
	p.d.notice("")
	p.number.SetText(string(value))
	p.number.CursorColumn = len(value)
	p.number.Refresh()
}

func (p *phonePanel) keypad(items *fyne.Container) {
	items.Add(border(nil, nil, button("+", nil, func() { p.edit("+") }), button("", backspaceIcon, func() { p.edit("back") }), p.number))
	items.Add(phoneKeys(p.edit, p.busy))
	items.Add(row(button("Сервисные коды", theme.ListIcon(), p.codes), stretch(), button("Очистить", theme.ContentClearIcon(), func() { p.edit("clear") })))
}

var backspaceIcon = theme.NewThemedResource(fyne.NewStaticResource("erase.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill-rule="evenodd" d="M1 12l6-8h16v16H7ZM4 12l4 6h13V6H8Zm6-3 1-1 3 3 3-3 1 1-3 3 3 3-1 1-3-3-3 3-1-1 3-3Z"/></svg>`)))

// Serialize INFO digits for this call only. Never persist digits (IVR PINs)
// in the journal, entry, logs or vault. The hangup control stays available.
func (p *phonePanel) startTones(m *phoneMedia, session, id string) {
	m.tones = make(chan string, 16)
	go func() {
		for {
			select {
			case <-m.ctx.Done():
				return
			case key := <-m.tones:
				ctx, cancel := context.WithTimeout(m.ctx, 4*time.Second)
				_, err := p.c.phoneCommand(ctx, phoneRequest{Action: "dtmf", Session: session, CallID: id, Digit: key})
				cancel()
				if err != nil && m.ctx.Err() == nil {
					fyne.Do(func() {
						if p.media == m {
							p.d.notice("Не удалось передать тональный сигнал")
						}
					})
				}
			}
		}
	}()
}

func (p *phonePanel) tone(key string) {
	c, m := p.state.Call, p.media
	if p.busy || m == nil || c == nil || c.ID != p.mediaID || c.State != "active" || c.Direction != "outbound" || len(key) != 1 || !strings.Contains("0123456789*#", key) {
		return
	}
	select {
	case m.tones <- key:
		p.d.notice("")
	default:
		p.d.notice("Дождитесь передачи предыдущих сигналов")
	}
}

func (p *phonePanel) soundSettings() {
	ringtone := widget.NewCheck("Звук входящего вызова", func(on bool) {
		p.ring = on
		if !on {
			p.silence()
		} else {
			p.apply(p.state)
		}
	})
	ringtone.SetChecked(p.ring)
	mute := widget.NewCheck("Начинать разговор без микрофона", func(on bool) { p.startMuted = on })
	mute.SetChecked(p.startMuted)
	dialog.ShowCustom("Настройки телефона", "Готово", sized(402, 1, col(ringtone, mute, wrap("Для звука используются устройства по умолчанию. Выберите их в настройках системы. Параметры действуют до выхода из раздела."))), p.d.w)
}

type serviceCodes struct {
	Time struct {
		Enabled bool
		Code    string
	}
	Services   []struct{ Action, Code string }
	Queue      []struct{ Action, Prefix string }
	Extensions []string `json:"queue_extensions"`
}

func (p *phonePanel) codes() {
	content := col(hint("Загрузка…"))
	box := dialog.NewCustom("Сервисные коды", "Закрыть", sized(450, 360, container.NewVScroll(content)), p.d.w)
	box.Show()
	work(p.d, func() (serviceCodes, error) {
		var codes serviceCodes
		err := p.c.get(api+"sip/service-codes", &codes)
		return codes, err
	}, func(c serviceCodes) {
		content.RemoveAll()
		add := func(code, label string) {
			if !phoneNumber.MatchString(code) {
				return
			}
			content.Add(border(nil, nil, button(code, nil, func() { p.number.SetText(code); box.Hide() }), nil, wrap(label)))
		}
		if c.Time.Enabled {
			add(c.Time.Code, "Точное время")
		}
		for _, s := range c.Services {
			label := serviceLabels[s.Action]
			if label != "" {
				add(s.Code, label)
			}
		}
		for _, ext := range c.Extensions {
			for _, q := range c.Queue {
				add(q.Prefix+ext, first(serviceLabels[q.Action], q.Action)+" · "+ext)
			}
		}
		if len(content.Objects) == 0 {
			content.Add(hint("Нет доступных кодов"))
		}
	}, func(err error) { set(content, wrap(err.Error())) })
}

var serviceLabels = map[string]string{
	"call_pickup":               "Перехват вызова в группе",
	"echo_test":                 "Эхо-тест",
	"forward_no_answer_enable":  "Включить переадресацию по неответу · добавьте номер",
	"forward_no_answer_disable": "Отключить переадресацию по неответу",
	"my_extension":              "Мой добавочный",
	"call_waiting_enable":       "Включить ожидание второго вызова",
	"call_waiting_disable":      "Выключить ожидание второго вызова",
	"forward_enable":            "Включить переадресацию · добавьте номер",
	"forward_disable":           "Отключить переадресацию",
	"dnd_enable":                "Включить «Не беспокоить»",
	"dnd_disable":               "Отключить «Не беспокоить»",
	"forward_busy_enable":       "Включить переадресацию по занятости · добавьте номер",
	"forward_busy_disable":      "Отключить переадресацию по занятости",
	"my_voicemail":              "Моя голосовая почта",
	"join":                      "Войти в очередь", "leave": "Выйти из очереди", "pause": "Пауза в очереди", "resume": "Вернуться в очередь",
}
