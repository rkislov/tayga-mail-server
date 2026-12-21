// SPDX-License-Identifier: Apache-2.0
package main

import (
	"encoding/json"
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
)

func TestLiveCaptionSelection(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	var sent []string
	send := func(code string) error { sent = append(sent, code); return nil }
	c := &liveCaptions{send: send}
	bar, refresh := c.controls()
	now := time.Now()
	receive := func(s string) { c.receive([]byte(s), now); refresh() }
	if bar.Visible() {
		t.Fatal("unavailable captions")
	}
	receive(`{"state":"off"}`)
	if !bar.Visible() || len(sent) != 0 {
		t.Fatal("must opt in")
	}
	c.choose("xx")
	c.choose("ar")
	receive(`{"state":"ready","lang":"ar","active":true}`)
	receive(`{"lang":"en","text":"wrong language"}`)
	if c.snapshot(now).text != "" {
		t.Fatal("wrong language")
	}
	receive(`{"lang":"ar","text":"مرحبا","final":true}`)
	if len(sent) != 1 || sent[0] != "ar" || c.snapshot(now).text != "مرحبا" || c.snapshot(now.Add(5*time.Second)).text != "" {
		t.Fatal("caption lifecycle")
	}
	c.closed()
	refresh()
	if bar.Visible() {
		t.Fatal("bar still visible")
	}
	next := &liveCaptions{send: send}
	next.choose(c.language())
	next.receive([]byte(`{"state":"off"}`), now)
	if len(sent) != 2 || sent[1] != "ar" {
		t.Fatal("language lost on recovery")
	}
	next.receive([]byte(`{"state":"denied"}`), now)
	next.receive([]byte(`{"lang":"ar","text":"late"}`), now)
	if next.language() != "off" || next.snapshot(now).text != "" {
		t.Fatal("permission revoked")
	}
}

// TestCaptionRenderClock measures to a software-rendered Fyne frame. The
// named pipe links the two test binaries only, never production meetings.
func TestCaptionRenderClock(t *testing.T) {
	path := os.Getenv("TAYGA_TEST_CAPTION_PIPE")
	if path == "" {
		t.Skip("needs a synthetic SFU caption feed")
	}
	app := test.NewApp()
	defer app.Quit()
	app.Settings().SetTheme(desktopTheme{theme.DefaultTheme()})
	win := app.NewWindow("Тайга")
	defer win.Close()
	type frame struct {
		Start int64
		Line  json.RawMessage
	}
	feed := make(chan frame, 128)
	go func() {
		defer close(feed)
		f, err := os.Open(path)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		decoder := json.NewDecoder(f)
		for {
			var msg frame
			err := decoder.Decode(&msg)
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			feed <- msg
		}
	}()
	var langs [4]liveCaptions
	var refresh [4]func()
	var seen [4]bool
	bars := col()
	for i := range langs {
		c := &langs[i]
		c.send = func(string) error { return nil }
		c.receive([]byte(`{"state":"ready","lang":"`+captionCodes[i+1]+`","active":true}`), time.Now())
		bar, draw := c.controls()
		refresh[i] = draw
		draw()
		bars.Add(bar)
	}
	win.SetContent(tile(bars))
	win.Resize(fyne.NewSize(890, 240))
	win.Show()
	clock := time.NewTicker(100 * time.Millisecond)
	defer clock.Stop()
	var start time.Time
	var finals [4]bool
	for {
		select {
		case msg, ok := <-feed:
			if !ok {
				for i, yes := range seen {
					if !yes || !finals[i] {
						t.Fatal("missing", captionCodes[i+1])
					}
				}
				if dir := os.Getenv("TAYGA_TEST_CAPTION_SCREEN"); dir != "" {
					f, err := os.Create(filepath.Join(dir, "captions-c12.png"))
					if err != nil {
						t.Fatal(err)
					}
					defer f.Close()
					if err := png.Encode(f, win.Canvas().Capture()); err != nil {
						t.Fatal(err)
					}
				}
				return
			}
			var e struct {
				Lang  string
				Final bool
			}
			if json.Unmarshal(msg.Line, &e) != nil || captionIndex(e.Lang) == 0 {
				t.Fatal("invalid caption")
			}
			start = time.Unix(0, msg.Start)
			i := captionIndex(e.Lang) - 1
			langs[i].receive(msg.Line, time.Now())
			finals[i] = e.Final
		case now := <-clock.C:
			var pending [4]bool
			for i, draw := range refresh {
				draw()
				pending[i] = !seen[i] && langs[i].snapshot(now).text != ""
			}
			if pending == [4]bool{} {
				continue
			}
			// All rows occupy the same window and are drawn in the same frame.
			_ = win.Canvas().Capture()
			delay := time.Since(start)
			for i, measure := range pending {
				if !measure {
					continue
				}
				t.Logf("%s first Fyne frame %s", captionCodes[i+1], delay.Round(time.Millisecond))
				if delay > 3*time.Second || delay <= 0 {
					t.Errorf("unexpected delay %s", delay)
				}
				seen[i] = true
			}
		}
	}
}

func TestLiveTranscriptAttribution(t *testing.T) {
	c := liveCaptions{send: func(string) error { return nil }}
	now := time.Now()
	for _, message := range []string{
		`{"state":"ready","lang":"ru"}`,
		`{"lang":"ru","text":"промежуточный текст"}`,
		`{"lang":"ru","name":"Зал","text":"готово","voice":2,"ms":7000,"final":true}`,
		`{"lang":"ru","summary":"Результаты"}`,
	} {
		c.receive([]byte(message), now)
	}
	if len(c.history) != 1 || c.history[0] != "00:00:07  Зал · Голос 2 · готово" || c.summary != "Результаты" {
		t.Fatal(c.history, c.summary)
	}
	c.receive([]byte(`{"state":"denied"}`), now)
	if len(c.history) != 0 || c.summary != "" {
		t.Fatal("history retained after revocation")
	}
}

func TestLiveTranscriptGap(t *testing.T) {
	c := liveCaptions{send: func(string) error { return nil }}
	now := time.Now()
	for _, message := range []string{
		`{"state":"ready","lang":"ru"}`,
		`{"lang":"ru","text":"готово","ms":4000,"final":true}`,
		`{"lang":"ru","text":"черновик"}`,
		`{"lang":"ru","text":"[Пропуск в стенограмме из-за перегрузки]","gap_ms":1700,"ms":5000,"final":true}`,
		`{"lang":"ru","text":"после","ms":6700,"final":true}`,
	} {
		c.receive([]byte(message), now)
	}
	if len(c.history) != 3 || c.history[0] != "00:00:04  готово" ||
		c.history[1] != "00:00:05  [Пропуск в стенограмме из-за перегрузки]" ||
		c.history[2] != "00:00:06  после" {
		t.Fatal(c.history)
	}
}
