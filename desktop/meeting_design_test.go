package main

import (
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

func TestMeetingDesignShapes(t *testing.T) {
	if len(meetingPresets) != 20 {
		t.Fatal("missing preset")
	}
	seen := map[string]bool{}
	for i, p := range meetingPresets {
		d := newMeetingDesign(i)
		for _, dim := range []image.Point{image.Pt(1100, 600), image.Pt(480, 300)} {
			if dim.X == 480 {
				d.width[0] = 80
				d.height[0] = 80
				d.width[1] = 160
				d.height[1] = 160
			}
			rects := d.rectangles(dim)
			key := fmt.Sprint(rects)
			if seen[key] {
				t.Fatal("duplicate layout", i)
			}
			seen[key] = true
			area := 0
			for j, r := range rects {
				if !r.In(image.Rectangle{Max: dim}) || r.Inset(5).Empty() {
					t.Fatal(p.name, r)
				}
				for _, other := range rects[:j] {
					if r.Overlaps(other) {
						t.Fatal(p.name, r, other)
					}
				}
				area += r.Dx() * r.Dy()
			}
			if area != dim.X*dim.Y {
				t.Fatal("hole", i)
			}
		}
	}
}

func TestMeetingDesignSeats(t *testing.T) {
	m, s := gridFixture(100)
	d := newMeetingDesign(17)
	d.hideSelf = true
	d.assign(0, "99")
	d.assign(1, reservedSeat)
	seen := map[string]bool{}
	for i := 0; ; i++ {
		seats, page, pages := d.arrange(s.Participants, m.slot, i, "14")
		if page != i || seats[0].ID != "99" || seats[1].Slot != -1 || seats[5].ID != "14" {
			t.Fatal(i, seats)
		}
		for _, person := range seats {
			if person.Slot == m.slot {
				t.Fatal("self leaked")
			}
			if person.Slot < 0 || person.ID == "99" || person.ID == "14" {
				continue
			}
			if seen[person.ID] {
				t.Fatal("duplicate", person)
			}
			seen[person.ID] = true
		}
		if i+1 == pages {
			break
		}
	}
	if len(seen) != 98 {
		t.Fatal("inaccessible participants", len(seen))
	}
	s.Participants[100].ID = "replacement"
	seats, _, _ := d.arrange(s.Participants, m.slot, 0, "14")
	if seats[0].Slot != -1 {
		t.Fatal("new occupant inherited old slot")
	}
	d.assign(2, "99")
	if d.seats[0] != "" {
		t.Fatal("duplicate pin")
	}
}

func TestMeetingDesignPollAndRecording(t *testing.T) {
	m, s := gridFixture(100)
	s.Participants[8].Screen = true
	s.CanRecord, s.Recording = true, true
	var requests []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		if e := json.NewDecoder(r.Body).Decode(&in); e != nil {
			t.Error(e)
		}
		requests = append(requests, in)
		_ = json.NewEncoder(w).Encode(s)
	}))
	defer srv.Close()
	m.c = newClient(t.Context(), nil, account{Origin: srv.URL})
	m.path = "/test"
	d := newMeetingDesign(2)
	d.hideSelf = true
	d.assign(1, "99")
	d.assign(2, "7")
	d.assign(3, reservedSeat)
	m.setDesign(d)
	m.recordCommand.Store(&recordCommand{"start", "speaker", "separate"})
	state, err := m.pollState(t.Context())
	if err != nil || state.design == nil || state.layout != designLayout || !state.Recording || !state.CanRecord || len(state.tiles) != 4 || state.tiles[1].ID != "99" || state.tiles[2].Slot != 0 || !state.tiles[2].Screen || state.tiles[3].Slot != -1 {
		t.Fatal("incorrect view", state.tiles, err)
	}
	if len(requests) != 2 || requests[0]["recording_action"] != "start" || requests[0]["recording_screen"] != "separate" || requests[0]["recording_layout"] != "speaker" || requests[1]["recording_action"] != nil || !slices.Equal(requests[1]["subscriptions"].([]any), []any{float64(7), float64(14), float64(99)}) {
		t.Fatal("wrong subscription or duplicate recording", requests)
	}
	m.recordCommand.Store(&recordCommand{action: "stop"})
	if _, err = m.requestState(t.Context(), true, nil); err != nil || requests[2]["recording_action"] != nil {
		t.Fatal("restart sent recording command")
	}
	if _, err = m.pollState(t.Context()); err != nil || requests[3]["recording_action"] != "stop" || requests[3]["recording_layout"] != nil {
		t.Fatal("stop action", err)
	}
	m.setLayout(0)
	if m.design.Load() != nil {
		t.Fatal("design survived speaker mode")
	}
}

func TestMeetingDesignEditor(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	a.Settings().SetTheme(desktopTheme{theme.DefaultTheme()})
	w := a.NewWindow("Тайга")
	defer w.Close()
	w.SetPadded(false)
	d := &desk{w: w, pane: container.NewStack()}
	w.SetContent(d.pane)
	w.Resize(fyne.NewSize(1100, 736))
	m, state := gridFixture(100)
	state.CanRecord = true
	state.Room.Participants = len(state.Participants)
	state.pages = 1
	m.setLayout(100)
	refresh, update := d.liveView(t.Context(), m, meeting{Title: "Совет команды"})
	refresh(state)
	update()
	capture := func(name string) {
		t.Helper()
		if dir := os.Getenv("TAYGA_DESKTOP_SCREENSHOTS"); dir != "" {
			f, err := os.Create(filepath.Join(dir, "meeting-"+name+".png"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err = png.Encode(f, w.Canvas().Capture()); err != nil {
				t.Fatal(err)
			}
		}
	}
	var walk func(obj) []obj
	walk = func(root obj) []obj {
		objects := []obj{root}
		var children []obj
		switch v := root.(type) {
		case *fyne.Container:
			children = v.Objects
		case fyne.Widget:
			children = test.WidgetRenderer(v).Objects()
		}
		for _, c := range children {
			objects = append(objects, walk(c)...)
		}
		return objects
	}
	lookup := func(text string) *widget.Button {
		t.Helper()
		root := obj(d.pane)
		if popup := w.Canvas().Overlays().Top(); popup != nil {
			root = popup
		}
		for _, o := range walk(root) {
			if b, ok := o.(*widget.Button); ok && b.Text == text {
				return b
			}
		}
		t.Fatal("button not found", text)
		return nil
	}
	test.Tap(lookup("Раскладка"))
	overlay := w.Canvas().Overlays().Top()
	var previews []*designPreview
	var selectSeat *widget.Select
	var widths []*widget.Slider
	for _, o := range walk(overlay) {
		switch c := o.(type) {
		case *designPreview:
			previews = append(previews, c)
		case *widget.Select:
			selectSeat = c
		case *widget.Slider:
			widths = append(widths, c)
		case *widget.Check:
			if c.Text == "Скрыть своё видео" {
				test.Tap(c)
			}
		}
	}
	if len(previews) != 2 || len(widths) != 2 || selectSeat == nil {
		t.Fatal("missing editor controls")
	}
	test.TapAt(previews[0], fyne.NewPos(5, 5))
	if len(previews[1].bounds) != 2 {
		t.Fatal("template not changed")
	}
	test.TapAt(previews[0], fyne.NewPos(172, 170))
	if len(previews[1].bounds) != 13 {
		t.Fatal("center template not selected")
	}
	selectSeat.SetSelectedIndex(5)
	test.TapAt(previews[1], fyne.NewPos(120, 12))
	selectSeat.SetSelectedIndex(1)
	widths[0].SetValue(140)
	widths[1].SetValue(120)
	capture("editor")
	test.Tap(lookup("Применить"))
	chosen := m.design.Load()
	if chosen == nil || !chosen.hideSelf || chosen.seats[0] != "3" || chosen.seats[1] != reservedSeat || chosen.width[1] != 140 || chosen.height[0] != 120 {
		t.Fatalf("edits lost %+v", chosen)
	}
	state.layout, state.design = designLayout, chosen
	state.tiles, state.page, state.pages = chosen.arrange(state.Participants, m.slot, 0, state.ActiveSpeaker)
	refresh(state)
	update()
	test.Tap(lookup("Записать"))
	if m.recordCommand.Load() != nil {
		t.Fatal("recording before consent")
	}
	capture("record-confirm")
	test.Tap(lookup("Отмена"))
	if m.recordCommand.Load() != nil {
		t.Fatal("recording after cancellation")
	}
	test.Tap(lookup("Записать"))
	test.Tap(lookup("Начать запись"))
	if cmd := m.recordCommand.Swap(nil); cmd == nil || *cmd != (recordCommand{"start", "grid", "combined"}) {
		t.Fatal("no command")
	}
	state.Recording = true
	fresh, _ := gridFixture(100)
	m.frames.frames = fresh.frames.frames
	refresh(state)
	update()
	capture("custom")
	test.Tap(lookup("Стоп"))
	if cmd := m.recordCommand.Swap(nil); cmd == nil || cmd.action != "stop" {
		t.Fatal("no stop")
	}
	state.CanRecord = false
	refresh(state)
	update()
	if lookup("Стоп").Visible() {
		t.Fatal("non-organizer recording controls")
	}
	capture("record-participant")
	state.CanRecord = true
	state.Recording = false
	state.RecordingStatus = "unavailable"
	refresh(state)
	if lookup("Сбой архива").Disabled() {
		t.Fatal("interrupted archive prevented a new recording")
	}
	state.RecordingStatus = "processing"
	refresh(state)
	if !lookup("Обработка").Disabled() {
		t.Fatal("processing must not start another recording")
	}
}
