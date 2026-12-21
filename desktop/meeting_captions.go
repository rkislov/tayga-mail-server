// SPDX-License-Identifier: Apache-2.0
package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	"github.com/pion/webrtc/v4"
)

var captionCodes = [...]string{"off", "ru", "en", "zh", "ar"}
var captionNames = []string{"Выкл.", "Русский", "Английский", "Китайский", "Арабский"}

type captionView struct {
	revision          uint64
	visible, active   bool
	lang, state, text string
	until             time.Time
}
type liveCaptions struct {
	history   []string
	summary   string
	mu        sync.Mutex
	view      captionView
	preferred string
	send      func(string) error
}

func captionIndex(code string) int {
	for i, lang := range captionCodes {
		if code == lang {
			return i
		}
	}
	return 0
}

func (c *liveCaptions) open(pc *webrtc.PeerConnection) {
	dc, err := pc.CreateDataChannel("tayga-captions-v1", nil)
	if err != nil {
		return
	} // optional, never fail a call
	c.mu.Lock()
	c.send = dc.SendText
	c.mu.Unlock()
	dc.OnClose(c.closed)
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		if msg.IsString {
			c.receive(msg.Data, time.Now())
		}
	})
}

func (c *liveCaptions) closed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.view = captionView{}
	c.history, c.summary = nil, ""
	c.send = nil
	// Keep only the language for automatic media recovery.
}

func (c *liveCaptions) language() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.preferred
}

func (c *liveCaptions) choose(lang string) {
	if lang != "off" && captionIndex(lang) == 0 {
		return
	}
	c.mu.Lock()
	c.preferred = lang
	if lang == "off" {
		c.history, c.summary = nil, ""
		c.view.revision++
	}
	c.view.text = ""
	send := c.send
	ready := c.view.visible
	c.mu.Unlock()
	if ready && send != nil && send(lang) != nil {
		c.closed()
	}
}

func (c *liveCaptions) receive(data []byte, now time.Time) {
	var ev struct {
		State, Lang, Text, Speaker, Name, Summary string
		Voice, MS                                 int
		Active, Final                             bool
	}
	if len(data) > 8192 || json.Unmarshal(data, &ev) != nil {
		return
	}
	c.mu.Lock()
	if c.send == nil {
		c.mu.Unlock()
		return
	}
	first := !c.view.visible
	resume := c.preferred
	switch ev.State {
	case "off", "busy", "denied", "error", "loading", "ready":
		lang := "off"
		if ev.State == "ready" || ev.State == "loading" {
			if captionIndex(ev.Lang) == 0 {
				c.mu.Unlock()
				return
			}
			lang = ev.Lang
		}
		if lang == "off" {
			c.history, c.summary = nil, ""
		}
		c.view = captionView{revision: c.view.revision + 1, visible: true, lang: lang, state: ev.State, active: ev.Active}
		c.preferred = lang
	case "":
		if c.view.state != "ready" || ev.Lang != c.view.lang || c.preferred == "off" {
			break
		}
		if ev.Summary != "" && len(ev.Summary) <= 4096 {
			c.summary = ev.Summary
			c.view.revision++
			break
		}
		if strings.TrimSpace(ev.Text) != "" && len(ev.Text) <= 3072 {
			name := strings.Join(strings.Fields(ev.Name), " ")
			if name == "" && ev.Speaker != "" {
				name = "Микрофон " + string([]rune(ev.Speaker)[:min(6, len([]rune(ev.Speaker)))])
			}
			if ev.Voice > 0 {
				name += fmt.Sprintf(" · Голос %d", ev.Voice)
			}
			c.view.text = ev.Text
			if name != "" {
				c.view.text = name + " · " + ev.Text
			}
			c.view.until = now.Add(6500 * time.Millisecond)
			if ev.Final {
				sec := max(0, ev.MS/1000)
				c.history = append(c.history, fmt.Sprintf("%02d:%02d:%02d  %s", sec/3600, sec/60%60, sec%60, c.view.text))
				if len(c.history) > 500 {
					c.history[0] = ""
					c.history = c.history[1:]
				}
				c.view.revision++
				c.view.until = now.Add(4500 * time.Millisecond)
			}
		}
	}
	c.mu.Unlock()
	if first && ev.State == "off" && captionIndex(resume) > 0 {
		c.choose(resume)
	}
}

func (c *liveCaptions) snapshot(now time.Time) captionView {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !now.Before(c.view.until) {
		c.view.text = ""
	}
	return c.view
}

// Render only on the Fyne clock. Pion callbacks never touch the widgets.
func (c *liveCaptions) controls() (*fyne.Container, func()) {
	display := wrap("")
	pick := &widget.Select{Options: captionNames, PlaceHolder: "Выберите язык"}
	pick.ExtendBaseWidget(pick)
	syncing := false
	pick.OnChanged = func(_ string) {
		if i := pick.SelectedIndex(); !syncing && i >= 0 {
			c.choose(captionCodes[i])
		}
	}
	history := wrap("")
	panel := container.NewVScroll(history)
	panel.SetMinSize(fyne.NewSize(220, 165))
	panel.Hide()
	var toggle *widget.Button
	drawHistory := func() {
		c.mu.Lock()
		text := strings.Join(c.history, "\n")
		summary := c.summary
		c.mu.Unlock()
		if summary != "" {
			text += "\n\nИтоги встречи\n" + summary
		}
		if text == "" {
			text = "Здесь появятся завершённые реплики. При выходе или отключении субтитров список очистится."
		}
		history.SetText(text)
		panel.ScrollToBottom()
	}
	collapse := func() { panel.Hide(); history.SetText(""); toggle.SetText("Стенограмма") }
	toggle = widget.NewButton("Стенограмма", func() {
		if panel.Visible() {
			collapse()
			return
		}
		if captionIndex(c.language()) == 0 {
			c.choose("ru")
		}
		toggle.SetText("Скрыть")
		panel.Show()
		drawHistory()
	})
	bar := col(border(nil, nil, row(widget.NewLabel("Субтитры"), pick), toggle, display), panel)
	bar.Hide()
	var last captionView
	refresh := func() {
		v := c.snapshot(time.Now())
		if last == v {
			return
		}
		if !v.visible || v.lang == "off" {
			collapse()
		} else if panel.Visible() && v.revision != last.revision {
			drawHistory()
		}
		last = v
		if !v.visible {
			display.SetText("")
			bar.Hide()
			return
		}
		syncing = true
		pick.SetSelectedIndex(captionIndex(v.lang))
		syncing = false
		text := v.text
		if text == "" {
			switch v.state {
			case "denied":
				text = "Нет доступа к основному аудиоканалу"
			case "error":
				text = "Распознавание недоступно"
			case "busy":
				text = "Все обработчики заняты. Повторите позже."
			case "loading":
				text = "Загрузка языковых моделей…"
			default:
				if v.active {
					text = "Идёт распознавание речи"
				}
			}
		}
		display.Alignment = fyne.TextAlignLeading
		if v.lang == "ar" && v.text != "" {
			display.Alignment = fyne.TextAlignTrailing
		}
		display.SetText(text)
		bar.Show()
	}
	return bar, refresh
}
