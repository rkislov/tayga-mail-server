// SPDX-License-Identifier: Apache-2.0
package main

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"
	"github.com/pion/webrtc/v4"
)

var captionCodes = [...]string{"off", "ru", "en", "zh", "ar"}
var captionNames = []string{"Выкл.", "Русский", "Английский", "Китайский", "Арабский"}

type captionView struct {
	visible, active   bool
	lang, state, text string
	until             time.Time
}
type liveCaptions struct {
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
		State, Lang, Text string
		Active, Final     bool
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
		c.view = captionView{visible: true, lang: lang, state: ev.State, active: ev.Active}
		c.preferred = lang
	case "":
		if c.view.state == "ready" && ev.Lang == c.view.lang && strings.TrimSpace(ev.Text) != "" && len(ev.Text) <= 3072 {
			c.view.text = ev.Text
			c.view.until = now.Add(6500 * time.Millisecond)
			if ev.Final {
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
	bar := border(nil, nil, row(widget.NewLabel("Субтитры"), pick), nil, display)
	bar.Hide()
	var last captionView
	refresh := func() {
		v := c.snapshot(time.Now())
		if last == v {
			return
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
