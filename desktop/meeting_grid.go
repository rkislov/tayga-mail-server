package main

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"weak"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/widget"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gomedium"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// A single Fyne texture for the entire stage. Only its changed rectangles are
// recomposed. A weak identity never keeps a participant's old video frame alive.
type meetingGrid struct {
	widget.BaseWidget
	picture       *canvas.Image
	surface       *image.RGBA
	face          font.Face
	cells         []meetingCell
	design        *meetingDesign
	rectangles    []image.Rectangle
	columns, rows int
	pin           func(stream)
}

type meetingCell struct {
	person   participant
	speaking bool
	source   stream
	frame    weak.Pointer[image.RGBA]
	caption  *image.RGBA
}

func newMeetingGrid(pin func(stream)) *meetingGrid {
	g := &meetingGrid{pin: pin, picture: canvas.NewImageFromImage(nil)}
	g.picture.ScaleMode = canvas.ImageScaleFastest
	g.picture.CornerRadius = 10
	g.ExtendBaseWidget(g)
	// The embedded Go font supports Cyrillic and can be used without access
	// to OS fonts or the Fyne render thread.
	if f, err := opentype.Parse(gomedium.TTF); err == nil {
		g.face, _ = opentype.NewFace(f, &opentype.FaceOptions{Size: 12, DPI: 72, Hinting: font.HintingFull})
	}
	return g
}

func (g *meetingGrid) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(g.picture)
}

func (g *meetingGrid) Tapped(e *fyne.PointEvent) {
	s := g.Size()
	if g.pin == nil || g.surface == nil || s.Width <= 0 || s.Height <= 0 || e.Position.X < 0 || e.Position.Y < 0 {
		return
	}
	bounds := g.surface.Bounds()
	pos := image.Pt(int(e.Position.X/s.Width*float32(bounds.Dx())), int(e.Position.Y/s.Height*float32(bounds.Dy())))
	for i, cell := range g.cells {
		if pos.In(g.rect(i)) {
			if cell.person.Camera || cell.person.Screen {
				g.pin(cell.source)
			}
			return
		}
	}
}

func (g *meetingGrid) rect(i int) image.Rectangle {
	if g.rectangles != nil {
		return g.rectangles[i].Inset(2)
	}
	s := g.surface.Bounds().Size()
	x, y := i%g.columns, i/g.columns
	return image.Rect(x*s.X/g.columns, y*s.Y/g.rows, (x+1)*s.X/g.columns, (y+1)*s.Y/g.rows).Inset(2)
}

// A full 100-camera subscription leaves no space for an extra local tile.
func meetingGridMembers(roster []participant, self, layout int) []participant {
	if len(roster) <= layout {
		return roster
	}
	out := make([]participant, 0, layout)
	for _, p := range roster {
		if p.Slot != self && len(out) < layout {
			out = append(out, p)
		}
	}
	return out
}

func (g *meetingGrid) paint(m *conference, roster []participant, speaker string) {
	g.paintDesign(m, roster, speaker, nil)
}

func (g *meetingGrid) paintDesign(m *conference, roster []participant, speaker string, design *meetingDesign) {
	size := g.Size()
	dim := image.Pt(min(1920, max(480, int(size.Width))), min(1080, max(300, int(size.Height))))
	resized := g.surface == nil || g.surface.Bounds().Size() != dim
	if resized {
		g.surface = image.NewRGBA(image.Rectangle{Max: dim})
		g.picture.Image = g.surface
	}
	changed := resized || len(roster) != len(g.cells) || g.design != design
	if changed {
		g.design, g.rectangles = design, nil
		if design != nil {
			g.rectangles = design.rectangles(dim)
		}
		g.cells = make([]meetingCell, len(roster))
		g.columns = min(10, max(1, int(math.Ceil(math.Sqrt(float64(len(roster)))))))
		if len(roster) == 50 {
			g.columns = 10
		}
		g.rows = max(1, (len(roster)+g.columns-1)/g.columns)
		draw.Draw(g.surface, g.surface.Bounds(), image.NewUniform(slate900), image.Point{}, draw.Src)
	}
	switching := m.switching.Load()
	for i, p := range roster {
		if p.Slot >= 0 && p.Slot == m.slot {
			p.Name = "Вы"
			p.Camera = m.camera.Load()
		} else if switching {
			p.Camera, p.Screen = false, false
		}
		key := stream{p.Slot, (!p.Camera || design != nil) && p.Screen}
		var frame *image.RGBA
		if p.Camera || p.Screen {
			frame = m.frames.get(key)
		}
		old := g.cells[i]
		cell := meetingCell{person: p, speaking: speaker != "" && p.ID == speaker, source: key, frame: weak.Make(frame), caption: old.caption}
		if old == cell {
			continue
		}
		r := g.rect(i)
		outline := color.Color(slate700)
		if cell.speaking {
			outline = color.NRGBA{52, 211, 153, 255}
		}
		inner := r.Inset(2)
		caption := inner
		caption.Min.Y = max(inner.Min.Y+4, inner.Max.Y-17)
		if old.caption == nil || old.person != p || old.speaking != cell.speaking {
			draw.Draw(g.surface, r, image.NewUniform(outline), image.Point{}, draw.Src)
			bar := slate900
			bar.A = 190
			if cell.speaking {
				bar = emerald800
			}
			cell.caption = image.NewRGBA(caption)
			draw.Draw(cell.caption, caption, image.NewUniform(bar), image.Point{}, draw.Src)
			name := first(one(p.Name), "Участник")
			if design != nil && p.ID != "" && design.seats[i] == p.ID {
				name = "• " + name
			}
			g.text(cell.caption, caption, name, false)
		}
		body := inner
		body.Max.Y = caption.Min.Y
		if frame == nil {
			draw.Draw(g.surface, inner, image.NewUniform(slate700), image.Point{}, draw.Src)
			if p.Slot < 0 && body.Dy() >= 16 {
				draw.Draw(g.surface, inner, image.NewUniform(slate900), image.Point{}, draw.Src)
				g.text(g.surface, body, "+", true)
			} else if body.Dy() >= 16 {
				g.text(g.surface, body, monogram(p.Name), true)
			}
		} else {
			src := frame.Bounds()
			// Center-crop cameras, preserve the full shared screen.
			dst := inner
			if key.screen {
				dst = meetingFit(body, src)
				draw.Draw(g.surface, inner, image.NewUniform(slate900), image.Point{}, draw.Src)
			} else {
				src = meetingFit(src, inner)
			}
			xdraw.NearestNeighbor.Scale(g.surface, dst, frame, src, draw.Src, nil)
		}
		draw.Draw(g.surface, caption, cell.caption, caption.Min, draw.Over)
		g.cells[i] = cell
		changed = true
	}
	if changed {
		g.picture.Refresh()
	}
}

func meetingFit(box, aspect image.Rectangle) image.Rectangle {
	w, h := box.Dx(), box.Dy()
	if w*aspect.Dy() > h*aspect.Dx() {
		w = max(1, h*aspect.Dx()/aspect.Dy())
	} else {
		h = max(1, w*aspect.Dy()/aspect.Dx())
	}
	start := box.Min.Add(image.Pt((box.Dx()-w)/2, (box.Dy()-h)/2))
	return image.Rectangle{Min: start, Max: start.Add(image.Pt(w, h))}
}

func (g *meetingGrid) text(dst *image.RGBA, r image.Rectangle, name string, center bool) {
	if g.face == nil {
		return
	}
	area := r.Inset(1)
	d := font.Drawer{Dst: dst.SubImage(area).(*image.RGBA), Src: image.White, Face: g.face}
	x := area.Min.X + 3
	if center {
		x = area.Min.X + (area.Dx()-d.MeasureString(name).Ceil())/2
	} else if d.MeasureString(name).Ceil() > area.Dx()-6 {
		tail := d.MeasureString("…").Ceil()
		for i := range name {
			if d.MeasureString(name[:i]).Ceil()+tail > area.Dx()-6 {
				name = name[:i] + "…"
				break
			}
		}
	}
	d.Dot = fixed.P(x, area.Min.Y+area.Dy()/2+4)
	d.DrawString(name)
}

// A speaker change can reorder the subscribed lanes. Keep a manual focus
// on the same session if it is still visible, never on a reused lane.
func (m *conference) reconcileFocus(before, after []participant, focus stream) stream {
	next := m.reconcile(before, after, focus)
	if focus.slot < 0 || next.slot >= 0 {
		return next
	}
	for _, old := range before {
		if old.Slot != focus.slot || old.ID == "" {
			continue
		}
		for _, p := range after {
			if old.ID == p.ID && (focus.screen && p.Screen || !focus.screen && p.Camera) {
				return stream{p.Slot, focus.screen}
			}
		}
	}
	return next
}

// Prefer a manual selection, then shared content, the active speaker and
// finally any other camera. Never show another person under a pinned name.
func (m *conference) focusedFrame(roster []participant, speaker string, focus stream) (*image.RGBA, string) {
	var img *image.RGBA
	title := "Видеовстреча"
	best := 0
	for _, p := range roster {
		if p.Slot < 0 || p.Slot != m.slot && m.switching.Load() {
			continue
		}
		name := first(one(p.Name), "Участник")
		if p.Slot == m.slot {
			name = "Вы"
		}
		if img == nil && focus.slot < 0 && speaker != "" && p.ID == speaker {
			title = "Говорит  ·  " + name
		}
		for _, screen := range []bool{true, false} {
			key := stream{p.Slot, screen}
			if focus.slot >= 0 && key != focus || screen && !p.Screen || !screen && (!p.Camera || p.Slot == m.slot && !m.camera.Load()) {
				continue
			}
			rank, caption := 2, name
			switch {
			case screen:
				rank, caption = 4, "Экран  ·  "+name
			case speaker != "" && p.ID == speaker:
				rank, caption = 3, "Говорит  ·  "+name
			case p.Slot == m.slot:
				rank = 1
			}
			if rank <= best {
				continue
			}
			if frame := m.frames.get(key); frame != nil {
				img, title, best = frame, caption, rank
				if key == focus {
					title = "Закреплено  ·  " + caption
				}
			}
		}
	}
	return img, title
}
