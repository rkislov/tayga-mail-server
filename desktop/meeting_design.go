package main

import (
	"image"
	"slices"
)

// Each preset is a rectangular partition. A span joins adjacent grid cells
// into the large presentation area. Shared boundaries keep every tile within
// the stage when the user changes a row height or column width.
type meetingPreset struct {
	name       string
	cols, rows int
	cells      []image.Rectangle
}

func preset(name string, cols, rows int, spans ...image.Rectangle) meetingPreset {
	p := meetingPreset{name, cols, rows, nil}
	for y := range rows {
		for x := range cols {
			r := image.Rect(x, y, x+1, y+1)
			for _, span := range spans {
				if r.Min.In(span) {
					r = span
					break
				}
			}
			if r.Min == image.Pt(x, y) {
				p.cells = append(p.cells, r)
			}
		}
	}
	return p
}

var meetingPresets = []meetingPreset{
	preset("Диалог", 2, 1),
	preset("Трибуна", 3, 1),
	preset("Четыре окна", 2, 2),
	preset("Шесть окон", 3, 2),
	preset("Панель", 4, 2),
	preset("Девять окон", 3, 3),
	preset("Двенадцать окон", 4, 3),
	preset("Шестнадцать окон", 4, 4),
	preset("Двадцать окон", 5, 4),
	preset("Двадцать пять окон", 5, 5),
	preset("Слева и два справа", 3, 2, image.Rect(0, 0, 2, 2)),
	preset("Слева и три справа", 4, 3, image.Rect(0, 0, 3, 3)),
	preset("Справа и три слева", 4, 3, image.Rect(1, 0, 4, 3)),
	preset("Три под экраном", 3, 3, image.Rect(0, 0, 3, 2)),
	preset("Два ведущих", 4, 3, image.Rect(0, 0, 2, 2), image.Rect(2, 0, 4, 2)),
	preset("Панель по бокам", 4, 3, image.Rect(1, 0, 3, 3)),
	preset("Школа", 5, 3, image.Rect(1, 0, 4, 2)),
	preset("Докладчик в центре", 4, 4, image.Rect(1, 1, 3, 3)),
	preset("Пятьдесят окон", 10, 5),
	preset("Сто окон", 10, 10),
}

const (
	designLayout = -1
	reservedSeat = "-" // session IDs are UUIDs
)

type meetingDesign struct {
	template         int
	width, height    [10]int
	seats            [meetingWindows]string // empty = automatic, "-" = reserve, else session ID
	hideSelf, center bool
}

func newMeetingDesign(index int) meetingDesign {
	d := meetingDesign{template: index, center: true}
	for i := range d.width {
		d.width[i], d.height[i] = 100, 100
	}
	return d
}
func (d *meetingDesign) count() int { return len(meetingPresets[d.template].cells) }
func (d *meetingDesign) assign(i int, id string) {
	if id != "" && id != reservedSeat {
		for pos, old := range d.seats {
			if id == old {
				d.seats[pos] = ""
			}
		}
	}
	d.seats[i] = id
}

func (d *meetingDesign) rectangles(size image.Point) []image.Rectangle {
	p := meetingPresets[d.template]
	bounds := func(weights []int, length int) [11]int {
		var edges [11]int
		total := 0
		for i, w := range weights {
			total += w
			edges[i+1] = total
		}
		for i := range weights {
			edges[i+1] = edges[i+1] * length / total
		}
		return edges
	}
	x, y := bounds(d.width[:p.cols], size.X), bounds(d.height[:p.rows], size.Y)
	out := make([]image.Rectangle, len(p.cells))
	for i, r := range p.cells {
		out[i] = image.Rect(x[r.Min.X], y[r.Min.Y], x[r.Max.X], y[r.Max.Y])
	}
	return out
}

// Keep reservations and session pins in the same position on every page.
// Only automatic seats paginate. Never allow a replacement using a former
// room slot to inherit a pinned person's identity.
func (d *meetingDesign) arrange(all []participant, self, requested int, speaker string) ([]participant, int, int) {
	tiles := make([]participant, d.count())
	taken := make(map[string]bool)
	seats := make([]int, 0, len(tiles))
	for i := range tiles {
		tiles[i] = participant{Slot: -1, Name: "Свободно"}
		id := d.seats[i]
		if id == "" {
			seats = append(seats, i)
			continue
		}
		tiles[i].Name = "Резерв"
		if id != reservedSeat {
			taken[id] = true
			for _, p := range all {
				if p.ID == id && p.Slot >= 0 && (!d.hideSelf || p.Slot != self) {
					tiles[i] = p
					break
				}
			}
		}
	}
	others := make([]participant, 0, len(all))
	var active participant
	for _, p := range all {
		if p.Slot < 0 || p.Slot == self && d.hideSelf || p.ID == "" || taken[p.ID] {
			continue
		}
		if d.center && p.ID == speaker && len(seats) > 0 {
			active = p
			continue
		}
		others = append(others, p)
	}
	if active.ID != "" {
		best, dist := 0, 1<<30
		for i, r := range d.rectangles(image.Pt(1000, 1000)) {
			if d.seats[i] != "" {
				continue
			}
			v := r.Min.Add(r.Max).Sub(image.Pt(1000, 1000))
			if delta := v.X*v.X + v.Y*v.Y; delta < dist {
				best, dist = i, delta
			}
		}
		tiles[best] = active
		seats = slices.DeleteFunc(seats, func(i int) bool { return i == best })
	}
	if len(seats) == 0 {
		return tiles, 0, 1
	}
	pages := max(1, (len(others)+len(seats)-1)/len(seats))
	page := min(max(0, requested), pages-1)
	start := page * len(seats)
	for i, p := range others[start:min(start+len(seats), len(others))] {
		tiles[seats[i]] = p
	}
	return tiles, page, pages
}

// The common screen is tied to lane zero. Preserve the visual order of
// the layout separately from the order on the wire.
func (m *conference) designSources(tiles []participant) []participant {
	remote := make([]participant, 0, len(tiles))
	for _, p := range tiles {
		if p.Slot >= 0 && p.Slot != m.slot && p.Slot < m.admitted.Room.Stage {
			remote = append(remote, p)
		}
	}
	// Moving a camera into the center should not switch media lanes and
	// invalidate decoded pictures if the set of sources is unchanged.
	slices.SortFunc(remote, func(a, b participant) int { return a.Slot - b.Slot })
	for i, p := range remote {
		if p.Screen {
			remote[0], remote[i] = remote[i], remote[0]
			break
		}
	}
	return remote
}
func (m *conference) setDesign(d meetingDesign) {
	m.page.Store(0)
	m.design.Store(&d)
	m.wakePoll()
}
