package main

import (
	"context"
	"fmt"
	"image"
	"image/draw"
	"slices"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

// Hit testing and the stage renderer use the same normalized boundaries.
type designPreview struct {
	widget.BaseWidget
	picture  *canvas.Image
	bounds   []image.Rectangle
	selected func(int)
}

func newDesignPreview(w, h int) *designPreview {
	pic := canvas.NewImageFromImage(image.NewRGBA(image.Rect(0, 0, w*2, h*2)))
	pic.SetMinSize(fyne.NewSize(float32(w), float32(h)))
	p := &designPreview{picture: pic}
	p.ExtendBaseWidget(p)
	return p
}
func (p *designPreview) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(p.picture)
}
func (p *designPreview) Tapped(e *fyne.PointEvent) {
	size := p.Size()
	if p.selected == nil || size.Width == 0 || size.Height == 0 {
		return
	}
	b := p.picture.Image.Bounds()
	point := image.Pt(int(float32(b.Dx())*e.Position.X/size.Width), int(float32(b.Dy())*e.Position.Y/size.Height))
	for i, r := range p.bounds {
		if point.In(r) {
			p.selected(i)
			return
		}
	}
}
func (p *designPreview) paint(d *meetingDesign, chosen int, icons bool) {
	img := p.picture.Image.(*image.RGBA)
	fill := func(box image.Rectangle, ink image.Image) { draw.Draw(img, box, ink, image.Point{}, draw.Src) }
	fill(img.Rect, image.NewUniform(slate50))
	if icons {
		p.bounds = make([]image.Rectangle, len(meetingPresets))
		w, h := img.Rect.Dx()/5, img.Rect.Dy()/4
		for i := range meetingPresets {
			x, y := i%5*w, i/5*h
			box := image.Rect(x, y, x+w, y+h)
			p.bounds[i] = box
			ink := slate500
			if i == d.template {
				ink = emerald700
				fill(box.Inset(1), image.NewUniform(emerald100))
			}
			box = box.Inset(9)
			preset := newMeetingDesign(i)
			for _, r := range preset.rectangles(box.Size()) {
				fill(r.Inset(1).Add(box.Min), image.NewUniform(ink))
			}
		}
	} else {
		p.bounds = d.rectangles(img.Rect.Size())
		for i, r := range p.bounds {
			ink := slate400
			switch d.seats[i] {
			case "":
			case reservedSeat:
				ink = slate200
			default:
				ink = teal900
			}
			if i == chosen {
				ink = emerald700
			}
			fill(r.Inset(3), image.NewUniform(ink))
		}
	}
	p.picture.Refresh()
}

func (d *desk) editMeetingDesign(ctx context.Context, m *conference, catalog []participant, apply func()) {
	draft := newMeetingDesign(17)
	if saved := m.design.Load(); saved != nil {
		draft = *saved
	}
	icons := newDesignPreview(345, 194)
	board := newDesignPreview(355, 194)
	current := line("", true)
	seat := line("", true)
	hide := widget.NewCheck("Скрыть своё видео", nil)
	center := widget.NewCheck("Центрировать докладчика", nil)
	hide.SetChecked(draft.hideSelf)
	center.SetChecked(draft.center)
	width, height := widget.NewSlider(80, 160), widget.NewSlider(80, 160)
	width.Step, height.Step = 5, 5
	options := []string{"Заполнять автоматически", "Оставить пустым"}
	ids := []string{"", reservedSeat}
	for _, person := range catalog {
		if person.Slot < 0 || person.ID == "" || person.Slot == m.slot {
			continue
		}
		name := []rune(first(one(person.Name), "Участник"))
		if len(name) > 27 {
			name = append(name[:26], '…')
		}
		options = append(options, fmt.Sprintf("Закрепить · %s  №%d", string(name), len(ids)-1))
		ids = append(ids, person.ID)
	}
	for _, id := range draft.seats[:draft.count()] {
		if !slices.Contains(ids, id) {
			options = append(options, fmt.Sprintf("Участник вышел · №%d", len(ids)-1))
			ids = append(ids, id)
		}
	}
	picker := &widget.Select{Options: options, PlaceHolder: "Выберите участника"}
	picker.ExtendBaseWidget(picker)
	selected := 0
	loading := false
	redraw := func() {
		board.paint(&draft, selected, false)
		r := board.bounds[selected]
		b := board.picture.Image.Bounds()
		seat.SetText(fmt.Sprintf("Окно %d   ·   %d %% × %d %%", selected+1, 100*r.Dx()/b.Dx(), 100*r.Dy()/b.Dy()))
	}
	choose := func(i int) {
		loading = true
		selected = i
		p := meetingPresets[draft.template]
		r := p.cells[i]
		current.SetText(fmt.Sprintf("%s  ·  %d", p.name, draft.count()))
		picker.SetSelectedIndex(slices.Index(ids, draft.seats[i]))
		width.SetValue(float64(draft.width[r.Min.X]))
		height.SetValue(float64(draft.height[r.Min.Y]))
		width.Enable()
		height.Enable()
		if r.Dx() == p.cols {
			width.Disable()
		}
		if r.Dy() == p.rows {
			height.Disable()
		}
		loading = false
		redraw()
	}
	width.OnChanged = func(f float64) {
		if loading {
			return
		}
		r := meetingPresets[draft.template].cells[selected]
		for x := r.Min.X; x < r.Max.X; x++ {
			draft.width[x] = int(f)
		}
		redraw()
	}
	height.OnChanged = func(f float64) {
		if loading {
			return
		}
		r := meetingPresets[draft.template].cells[selected]
		for y := r.Min.Y; y < r.Max.Y; y++ {
			draft.height[y] = int(f)
		}
		redraw()
	}
	picker.OnChanged = func(_ string) {
		if !loading && picker.SelectedIndex() >= 0 {
			draft.assign(selected, ids[picker.SelectedIndex()])
			redraw()
		}
	}
	board.selected = choose
	icons.selected = func(i int) {
		if draft.template != i {
			next := newMeetingDesign(i)
			copy(next.seats[:next.count()], draft.seats[:draft.count()])
			draft = next
		}
		icons.paint(&draft, 0, true)
		choose(0)
	}
	icons.selected(draft.template)
	left := col(current, icons, hide, center, hint("Настройки действуют только для вас."))
	right := col(seat, board, picker, border(nil, nil, sized(80, 1, line("Ширина", false)), nil, width), border(nil, nil, sized(80, 1, line("Высота", false)), nil, height))
	body := col(row(left, blank(4, 1), right), hint("Выберите схему слева и окно справа. Соседние окна подстроятся под его размер."))
	panel := dialog.NewCustomConfirm("Раскладка встречи", "Применить", "Отмена", body, func(ok bool) {
		if ok && ctx.Err() == nil {
			draft.hideSelf, draft.center = hide.Checked, center.Checked
			m.setDesign(draft)
			apply()
		}
	}, d.w)
	panel.Show()
	closeOnMeetingEnd(ctx, panel)
}

func closeOnMeetingEnd(ctx context.Context, panel dialog.Dialog) {
	stop := context.AfterFunc(ctx, func() { fyne.Do(panel.Hide) })
	panel.SetOnClosed(func() { stop() })
}
