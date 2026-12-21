// SPDX-License-Identifier: Apache-2.0
package main

import (
	"encoding/json"
	"io"
	"os"
	"slices"
	"strconv"
	"sync"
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
		captions    liveCaptions
		win         fyne.Window
		draw        func()
		first       time.Duration
		changed     bool
		end, phrase int64
		delays      []int64
		drawn       map[int64]int64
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
		Room        int
		Start       int64
		Line        json.RawMessage
		End, Phrase int64
	}
	// Read the transport independently of layout, as the real WebRTC
	// client does. Apply every final but paint only the latest view per tick.
	var mu sync.Mutex
	var pending []frame
	var coalesced int
	done := make(chan struct{})
	go func() {
		defer close(done)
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
			mu.Lock()
			pending = append(pending, m)
			mu.Unlock()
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
			if p.captions.snapshot(time.Now()).text == "" {
				continue
			}
			if p.end != 0 {
				now := time.Now()
				p.delays = append(p.delays, (now.UnixNano()-p.end)/1000)
				if p.drawn == nil {
					p.drawn = map[int64]int64{}
				}
				if _, ok := p.drawn[p.phrase]; !ok {
					p.drawn[p.phrase] = now.Sub(start).Microseconds()
				}
			}
			if p.first != 0 {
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
	for finished := false; !finished; {
		select {
		case <-done:
			finished = true
		case <-clock.C:
		}
		mu.Lock()
		batch := pending
		pending = nil
		mu.Unlock()
		for _, msg := range batch {
			msg.Room -= offset
			if msg.Room < 0 || msg.Room >= count || msg.Start <= 0 || (!start.IsZero() && start.UnixNano() != msg.Start) {
				t.Fatal("invalid frame source")
			}
			start = time.Unix(0, msg.Start)
			p := &rooms[msg.Room]
			p.captions.receive(msg.Line, time.Now())
			p.end, p.phrase = msg.End, msg.Phrase
			if p.changed {
				coalesced++
			}
			p.changed = true

		}
		paint()
	}
	t.Logf("coalesced=%d", coalesced)
	var rendered, within, transcripts int
	var ages []int64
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
		ages = append(ages, p.delays...)
		if len(p.drawn) > 0 {
			for stamp, us := range p.drawn {
				t.Logf("panel=%d phrase_us=%d drawn_us=%d", i+offset, (stamp-start.UnixNano())/1000, us)
			}
		}
		t.Logf("room=%d frame_us=%d lines=%d", i+offset, p.first.Microseconds(), len(p.captions.history))
	}
	t.Logf("rooms=%d rendered=%d within3s=%d transcripts=%d", count, rendered, within, transcripts)
	if n := len(ages); n > 0 {
		slices.Sort(ages)
		fast, _ := slices.BinarySearch(ages, int64(3000001))
		t.Logf("draws=%d timely=%d ui_p95_us=%d ui_max_us=%d", n, fast, ages[(95*n-1)/100], ages[n-1])
		if fast != n {
			t.Error("late subtitle updates")
		}
	}
	if within != count || transcripts != count {
		t.Error("missing or delayed captions")
	}
}
