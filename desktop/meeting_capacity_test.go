// SPDX-License-Identifier: Apache-2.0
package main

import (
	"encoding/json"
	"io"
	"os"
	"strconv"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
)

// One software-rendered caption panel per independent test room. The
// producer is the local synthetic WebRTC test, never a user's meeting.
func TestCaptionCapacityFrames(t *testing.T) {
	path := os.Getenv("TAYGA_TEST_CAPTION_PIPE")
	count, err := strconv.Atoi(os.Getenv("TAYGA_TEST_CAPACITY_ROOMS"))
	if path == "" || os.Getenv("TAYGA_TEST_CAPACITY_ROOMS") == "" {
		t.Skip("requires local capacity test")
	}
	if err != nil || count < 1 || count > 250 {
		t.Fatal("invalid number of rooms")
	}
	offset := 0
	if value := os.Getenv("TAYGA_TEST_CAPTION_VIEWERS"); value != "" {
		num, e := strconv.Atoi(value)
		index, e2 := strconv.Atoi(os.Getenv("TAYGA_TEST_VIEW_INDEX"))
		if e != nil || e2 != nil || num < 1 || num > min(count, 8) || index < 0 || index >= num {
			t.Fatal("invalid viewer index")
		}
		offset = (index*count + num - 1) / num
		count = ((index+1)*count+num-1)/num - offset
		path += "." + strconv.Itoa(index)
	}
	if st, e := os.Stat(path); e != nil || st.Mode()&os.ModeNamedPipe == 0 {
		t.Fatal("expected a local FIFO")
	}
	app := test.NewApp()
	defer app.Quit()
	app.Settings().SetTheme(desktopTheme{theme.DefaultTheme()})
	type panel struct {
		captions liveCaptions
		win      fyne.Window
		draw     func()
		first    time.Duration
		changed  bool
	}
	rooms := make([]panel, count)
	for i := range rooms {
		p := &rooms[i]
		p.captions.send = func(string) error { return nil }
		p.captions.receive([]byte(`{"state":"ready","lang":"ru","active":true}`), time.Now())
		bar, draw := p.captions.controls()
		p.draw = draw
		draw()
		p.win = app.NewWindow("Тайга")
		defer p.win.Close()
		p.win.SetContent(tile(bar))
		p.win.Resize(fyne.NewSize(890, 96))
		p.win.Show()
	}
	type frame struct {
		Room  int
		Start int64
		Line  json.RawMessage
	}
	stream := make(chan frame, 4096)
	go func() {
		defer close(stream)
		f, err := os.Open(path)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		decoder := json.NewDecoder(f)
		for {
			var m frame
			err := decoder.Decode(&m)
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			stream <- m
		}
	}()
	var start time.Time
	paint := func() {
		for i := range rooms {
			p := &rooms[i]
			if !p.changed {
				continue
			}
			p.draw()
			p.changed = false
			if p.first != 0 || p.captions.snapshot(time.Now()).text == "" {
				continue
			}
			if img := p.win.Canvas().Capture(); img == nil || img.Bounds().Empty() {
				t.Fatal("empty frame")
			}
			p.first = time.Since(start)
		}
	}
	clock := time.NewTicker(100 * time.Millisecond)
	defer clock.Stop()
	for stream != nil {
		select {
		case msg, ok := <-stream:
			if !ok {
				stream = nil
				break
			}
			msg.Room -= offset
			if msg.Room < 0 || msg.Room >= count || msg.Start <= 0 || (!start.IsZero() && start.UnixNano() != msg.Start) {
				t.Fatal("invalid frame source")
			}
			start = time.Unix(0, msg.Start)
			p := &rooms[msg.Room]
			p.captions.receive(msg.Line, time.Now())
			p.changed = true
		case <-clock.C:
			paint()
		}
	}
	paint()
	var rendered, within, transcripts int
	for i := range rooms {
		p := &rooms[i]
		if p.first > 0 {
			rendered++
			if p.first <= 3*time.Second {
				within++
			}
		}
		if len(p.captions.history) > 0 {
			transcripts++
		}
		t.Logf("room=%d frame_us=%d lines=%d", i+offset, p.first.Microseconds(), len(p.captions.history))
	}
	t.Logf("rooms=%d rendered=%d within3s=%d transcripts=%d", count, rendered, within, transcripts)
	if within != count || transcripts != count {
		t.Error("missing or delayed captions")
	}
}
