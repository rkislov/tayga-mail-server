package main

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

func gridFixture(n int) (*conference, meetingState) {
	m := &conference{slot: 499, pollNow: make(chan struct{}, 1)}
	m.admitted.Room.Stage = 500
	m.camera.Store(true)
	m.frames.frames = map[stream]still{}
	add := func(slot int, name string) participant {
		// Different RGB triples make repeated, missing or swapped sources visible.
		c := color.RGBA{byte(40 + slot*7%158), byte(62 + slot*23%133), byte(92 + slot*39%147), 255}
		img := image.NewRGBA(image.Rect(0, 0, 96, 54))
		draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
		m.frames.frames[stream{slot, false}] = still{img, time.Now()}
		return participant{Slot: slot, ID: fmt.Sprint(slot), Camera: true, Mic: true, Name: name}
	}
	s := meetingState{layout: n, pages: 5, ActiveSpeaker: "14", Participants: []participant{add(m.slot, "Вы")}}
	s.Room.Participants = 500
	names := []string{"А. Орлова", "О. Климов", "П. Лапин", "А. Филатова", "Б. Лесков", "И. Иванова", "М. Волков"}
	count := n
	if n == 50 {
		count--
	}
	for i := range count {
		s.Participants = append(s.Participants, add(i, names[i%len(names)]))
	}
	return m, s
}

func TestMeetingGridWindows(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	for _, n := range []int{50, 100} {
		m, s := gridFixture(n)
		var pin stream
		g := newMeetingGrid(func(k stream) { pin = k })
		g.Resize(fyne.NewSize(1100, 600))
		cells := meetingGridMembers(s.Participants, m.slot, n)
		g.paint(m, cells, s.ActiveSpeaker)
		if len(g.cells) != n || g.rows*g.columns != n || g.face == nil {
			t.Fatalf("grid %d shows %d cells", n, len(g.cells))
		}
		seen := map[color.RGBA]bool{}
		for i, cell := range cells {
			r := g.rect(i)
			x, y := r.Min.X+r.Dx()/2, r.Min.Y+r.Dy()/3
			got := g.surface.RGBAAt(x, y)
			want := m.frames.get(stream{cell.Slot, false}).RGBAAt(0, 0)
			if seen[got] || got != want {
				t.Fatalf("layout %d cell %d got %+v want %+v", n, i, got, want)
			}
			seen[got] = true
			if (g.surface.RGBAAt(r.Min.X, r.Min.Y) == (color.RGBA{52, 211, 153, 255})) != (cell.ID == s.ActiveSpeaker) {
				t.Fatalf("layout %d incorrect active border at %d", n, i)
			}
			test.TapAt(g, fyne.NewPos(float32(x), float32(y)))
			if pin != (stream{cell.Slot, false}) {
				t.Fatalf("layout %d incorrect focus for %d", n, i)
			}
		}
		if n == 100 && cells[0].Slot == m.slot || n == 50 && cells[0].Slot != m.slot {
			t.Fatal("wrong self tile policy")
		}
		// The same texture is reused. A lane change must hide prior pixels.
		buf := g.surface
		g.paint(m, cells, "15")
		if g.surface != buf {
			t.Fatal("unnecessary texture allocation")
		}
		m.switching.Store(true)
		g.paint(m, cells, "")
		if seen[g.surface.RGBAAt(1050, 20)] {
			t.Fatal("remote frame visible during switch")
		}
	}
}

func TestMeetingGridSpeaker(t *testing.T) {
	m, s := gridFixture(50)
	auto := stream{-1, false}
	img, label := m.focusedFrame(s.Participants, s.ActiveSpeaker, auto)
	if img != m.frames.get(stream{14, false}) || !strings.Contains(label, "Говорит") {
		t.Fatal("missing active camera")
	}
	s.Participants[2].Screen = true
	screen := stream{1, true}
	m.frames.frames[screen] = still{image.NewRGBA(image.Rect(0, 0, 1, 1)), time.Now()}
	img, label = m.focusedFrame(s.Participants, s.ActiveSpeaker, auto)
	if img != m.frames.get(screen) || !strings.Contains(label, "Экран") {
		t.Fatal("missing shared screen")
	}
	manual := stream{8, false}
	img, label = m.focusedFrame(s.Participants, s.ActiveSpeaker, manual)
	if img != m.frames.get(manual) || !strings.Contains(label, "Закреплено") {
		t.Fatal("manual camera lost")
	}
	m.frames.forget(manual)
	if img, _ = m.focusedFrame(s.Participants, s.ActiveSpeaker, manual); img != nil {
		t.Fatal("pinned stream replaced")
	}
	moved := []participant{{Slot: 8, ID: "new", Camera: true}, {Slot: 5, ID: "8", Camera: true}}
	if got := m.reconcileFocus(s.Participants, moved, manual); got != (stream{5, false}) {
		t.Fatal("manual focus followed the old slot")
	}
	voice := []participant{{Slot: 1, ID: "audio", Name: "Анна", Mic: true}}
	if img, label = m.focusedFrame(voice, "audio", auto); img != nil || !strings.Contains(label, "Анна") || !strings.Contains(label, "Говорит") {
		t.Fatal("missing audio-only speaker")
	}
}

func TestMeetingGridView(t *testing.T) {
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
	refresh, update := d.liveView(t.Context(), m, meeting{Title: "Общая встреча команды"})
	var grid *meetingGrid
	var advance *widget.Button
	modes := map[string]*widget.Button{}
	var visit func(obj)
	visit = func(o obj) {
		switch v := o.(type) {
		case *fyne.Container:
			for _, child := range v.Objects {
				visit(child)
			}
		case *widget.Button:
			modes[v.Text] = v
			if v.Icon != nil && v.Icon.Name() == theme.NavigateNextIcon().Name() {
				advance = v
			}
		case *meetingGrid:
			grid = v
		}
	}
	visit(d.pane)
	if modes["100 окон"] == nil || modes["50 окон"] == nil || modes["Докладчик"] == nil {
		t.Fatal("missing layout selector")
	}
	test.Tap(modes["100 окон"])
	if m.layout.Load() != 100 || len(m.pollNow) != 1 {
		t.Fatal("layout change did not request a poll")
	}
	refresh(state)
	update()
	visit(d.pane)
	if grid == nil || !grid.Visible() || len(grid.cells) != 100 {
		t.Fatal("100-window layout not shown")
	}
	if min := d.pane.MinSize(); min.Width > 1100 || min.Height > 736 {
		t.Fatalf("oversized controls: %v", min)
	}
	capture := func(name string) {
		t.Helper()
		if dir := os.Getenv("TAYGA_DESKTOP_SCREENSHOTS"); dir != "" {
			f, err := os.Create(filepath.Join(dir, name+".png"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err = png.Encode(f, w.Canvas().Capture()); err != nil {
				t.Fatal(err)
			}
		}
	}
	capture("meeting-grid-100")
	test.TapAt(grid, fyne.NewPos(15, 15))
	if grid.Visible() || m.pinned.Load() != 1 {
		t.Fatal("tap did not pin the camera")
	}
	capture("meeting-grid-focus")
	test.Tap(modes["Докладчик"])
	if m.layout.Load() != 0 || m.pinned.Load() != 0 {
		t.Fatal("speaker mode did not reset the layout")
	}
	state.layout = 0
	state.Participants = state.Participants[:7]
	refresh(state)
	update()
	if grid.Visible() || modes["Докладчик"].Importance != widget.HighImportance {
		t.Fatal("speaker mode did not return")
	}
	test.Tap(modes["50 окон"])
	fresh, state := gridFixture(50)
	refresh(state)
	m.frames.frames = fresh.frames.frames
	update()
	if !grid.Visible() || len(grid.cells) != 50 {
		t.Fatal("50-window layout not shown")
	}
	capture("meeting-grid-50")
	if advance == nil {
		t.Fatal("missing next page button")
	}
	test.TapAt(grid, fyne.NewPos(130, 20))
	if m.pinned.Load() == 0 {
		t.Fatal("missing focus before page change")
	}
	select {
	case <-m.pollNow:
	default:
	}
	test.Tap(advance)
	if m.pinned.Load() != 0 || m.page.Load() != 1 || len(m.pollNow) != 1 {
		t.Fatal("page change did not unpin and request fresh slots")
	}
	state.page = 1
	state.Participants = append([]participant(nil), state.Participants...)
	state.Participants[1].ID = "replacement"
	refresh(state)
	update()
	if !grid.Visible() || grid.cells[1].person.ID != "replacement" || m.frames.get(stream{0, false}) != nil {
		t.Fatal("old speaker visible after page change")
	}
}
