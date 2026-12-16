package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type mapPoint struct{ lat, lon float64 }

func parsePoint(raw string) (mapPoint, bool) {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, ";") {
		s = strings.ReplaceAll(s, ",", ".")
	} else {
		s = strings.ReplaceAll(s, ",", ";")
	}
	parts := strings.Split(s, ";")
	if len(parts) != 2 {
		return mapPoint{}, false
	}
	lat, e1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	lon, e2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	return mapPoint{lat, lon}, e1 == nil && e2 == nil && math.Abs(lat) <= 90 && math.Abs(lon) <= 180
}
func (m mapPoint) geo() string { return fmt.Sprintf("%.6f;%.6f", m.lat, m.lon) }

type calendarPlace struct{ Label, Geo string }

func (c *client) places(q string) ([]calendarPlace, error) {
	q = strings.TrimSpace(q)
	if len([]rune(q)) < 3 || len(q) > 200 {
		return nil, errors.New("Уточните адрес для поиска")
	}
	data, e := live[struct{ Places []calendarPlace }](c, calAPI+"places?q="+url.QueryEscape(q))
	if e != nil {
		return nil, e
	}
	var valid []calendarPlace
	for _, p := range data.Places {
		if m, ok := parsePoint(p.Geo); ok && strings.TrimSpace(p.Label) != "" {
			valid = append(valid, calendarPlace{one(p.Label), m.geo()})
		}
	}
	if len(valid) == 0 {
		return nil, errors.New("Место не найдено. Уточните адрес или укажите точку вручную.")
	}
	return valid, nil
}

const mapWidth, mapHeight = 448, 244
const mercatorLimit = 85.05112878

func (m mapPoint) pixels(z int) (float64, float64) {
	size := math.Ldexp(256, z)
	return (m.lon + 180) / 360 * size, (1 - math.Asinh(math.Tan(m.lat*math.Pi/180))/math.Pi) / 2 * size
}
func (m mapPoint) move(z int, dx, dy float64) mapPoint {
	x, y := m.pixels(z)
	size := math.Ldexp(256, z)
	return mapPoint{math.Atan(math.Sinh(math.Pi*(1-2*max(0, min(size, y+dy))/size))) * 180 / math.Pi, math.Mod((x+dx)/size*360+360, 360) - 180}
}

type tileRecord struct {
	Saved time.Time
	PNG   []byte
}

func decodeTile(raw []byte) (image.Image, error) {
	cfg, e := png.DecodeConfig(bytes.NewReader(raw))
	if e != nil || cfg.Width != 256 || cfg.Height != 256 {
		return nil, errors.New("Неверный формат фрагмента карты")
	}
	return png.Decode(bytes.NewReader(raw))
}

// Only an explicit map action requests imagery. This transport never carries
// an account token, a cookie, a search string, an event ID or a referrer.
func (c *client) mapTile(ctx context.Context, z, x, y int) (image.Image, error) {
	route := fmt.Sprintf("https://tile.openstreetmap.org/%d/%d/%d.png", z, x, y)
	id := c.scope(route)
	var cached tileRecord
	if c.vault != nil && c.vault.load(id, &cached) == nil && time.Since(cached.Saved) < 7*24*time.Hour {
		if pic, e := decodeTile(cached.PNG); e == nil {
			return pic, nil
		}
	}
	req, e := http.NewRequestWithContext(ctx, "GET", route, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("User-Agent", "TaygaDesktop/"+appVersion+" (calendar map; https://github.com/rkislov/tayga-mail-server)")
	resp, e := (&http.Client{Transport: c.http.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if e != nil {
		return nil, errors.New("Нет связи с картой")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Карта недоступна (HTTP %d)", resp.StatusCode)
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 512*1024+1))
	if e != nil || len(raw) > 512*1024 {
		return nil, errors.New("Не удалось получить фрагмент карты")
	}
	pic, e := decodeTile(raw)
	if e == nil && c.vault != nil {
		_ = c.vault.save(id, tileRecord{time.Now(), raw})
	}
	return pic, e
}

func (c *client) mapSnapshot(parent context.Context, m mapPoint, z int) (image.Image, error) {
	if !(math.Abs(m.lat) <= mercatorLimit && math.Abs(m.lon) <= 180) || z < 3 || z > 18 {
		return nil, errors.New("Точка вне области карты")
	}
	ctx, stop := context.WithTimeout(parent, 16*time.Second)
	defer stop()
	world := 1 << z
	cx, cy := m.pixels(z)
	left, top := int(math.Round(cx))-mapWidth/2, int(math.Round(cy))-mapHeight/2
	out := image.NewRGBA(image.Rect(0, 0, mapWidth, mapHeight))
	draw.Draw(out, out.Bounds(), image.NewUniform(slate100), image.Point{}, draw.Src)
	for y := max(0, top/256); y < world && y*256 < top+mapHeight; y++ {
		for x := int(math.Floor(float64(left) / 256)); x*256 < left+mapWidth; x++ {
			if e := ctx.Err(); e != nil {
				return nil, e
			}
			tile, e := c.mapTile(ctx, z, (x+world)%world, y)
			if e != nil {
				return nil, e
			}
			pos := image.Pt(x*256-left, y*256-top)
			draw.Draw(out, tile.Bounds().Add(pos), tile, image.Point{}, draw.Src)
		}
	}
	center := image.Pt(mapWidth/2, mapHeight/2)
	for y := -12; y <= 12; y++ {
		for x := -12; x <= 12; x++ {
			r := x*x + y*y
			if r > 121 {
				continue
			}
			var dot color.Color = color.White
			if r <= 81 && r > 9 {
				dot = color.RGBA{221, 38, 53, 255}
			}
			out.Set(center.X+x, center.Y+y, dot)
		}
	}
	return out, nil
}

type mapView struct {
	widget.BaseWidget
	pic  *canvas.Image
	pick func(float64, float64)
}

func (v *mapView) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(v.pic) }
func (v *mapView) Tapped(e *fyne.PointEvent) {
	s := v.Size()
	if v.pick != nil && s.Width > 0 && s.Height > 0 {
		v.pick(mapWidth*(float64(e.Position.X/s.Width)-.5), mapHeight*(float64(e.Position.Y/s.Height)-.5))
	}
}
func (p *calendarPage) showMap(point mapPoint, choose func(mapPoint)) {
	ctx, stop := context.WithCancel(p.c.ctx)
	zoom := 16
	ready := false
	box := container.NewStack()
	label := line("", true)
	var render func()
	minus := button("", theme.ZoomOutIcon(), func() {
		if zoom > 3 {
			zoom--
			render()
		}
	})
	plus := button("", theme.ZoomInIcon(), func() {
		if zoom < 18 {
			zoom++
			render()
		}
	})
	var dlg dialog.Dialog
	footer := row(stretch(), button("Закрыть", nil, func() { dlg.Hide() }))
	var accept *widget.Button
	note := "Метка показывает место события"
	if choose != nil {
		note = "Нажмите на карту, чтобы уточнить место"
		accept = action("Выбрать точку", theme.ConfirmIcon(), func() {
			if ready {
				choose(point)
				dlg.Hide()
			}
		})
		footer.Add(accept)
	}
	render = func() {
		pt, z := point, zoom
		label.SetText(fmt.Sprintf("%s   ·   %d", strings.Replace(pt.geo(), ";", ", ", 1), z))
		ready = false
		if accept != nil {
			accept.Disable()
		}
		plus.Disable()
		minus.Disable()
		set(box, container.NewCenter(hint("Загрузка карты…")))
		done := func() {
			if z < 18 {
				plus.Enable()
			}
			if z > 3 {
				minus.Enable()
			}
		}
		work(p.d, func() (image.Image, error) { return p.c.mapSnapshot(ctx, pt, z) }, func(img image.Image) {
			if ctx.Err() != nil {
				return
			}
			v := &mapView{pic: canvas.NewImageFromImage(img)}
			if choose != nil {
				v.pick = func(x, y float64) { point = pt.move(z, x, y); render() }
			}
			v.ExtendBaseWidget(v)
			set(box, v)
			ready = true
			if accept != nil {
				accept.Enable()
			}
			done()
		}, func(err error) {
			if ctx.Err() != nil {
				return
			}
			done()
			set(box, container.NewCenter(col(muted(err.Error()), button("Повторить", theme.ViewRefreshIcon(), render))))
		})
	}
	credit := widget.NewHyperlink("© OpenStreetMap contributors", nil)
	credit.OnTapped = func() { p.d.confirmWebLink("https://www.openstreetmap.org/copyright", true) }
	body := col(border(nil, nil, nil, row(minus, plus), label), sized(mapWidth, mapHeight, box), credit, muted(note), footer)
	dlg = dialog.NewCustomWithoutButtons("Карта", body, p.d.w)
	dlg.SetOnClosed(stop)
	dlg.Show()
	render()
}

func (p *calendarPage) askMap(m mapPoint, choose func(mapPoint)) {
	dialog.ShowCustomConfirm("Показать карту?", "Показать", "Отмена", sized(390, 1, wrap("OpenStreetMap получит ваш IP-адрес и запрос карты этого района. Текст события, адрес и участники не передаются.")), func(ok bool) {
		if ok {
			p.showMap(m, choose)
		}
	}, p.d.w)
}

func (p *calendarPage) locationEditor(place, geo *widget.Entry) obj {
	place.SetPlaceHolder("Адрес или название места")
	geo.SetPlaceHolder("Широта, долгота")
	place.OnChanged = func(string) { geo.SetText("") }
	preview := button("Карта", theme.ZoomFitIcon(), func() {
		pt, ok := parsePoint(geo.Text)
		if !ok {
			p.d.fail(errors.New("Выберите найденный адрес или укажите широту и долготу"))
			return
		}
		p.askMap(pt, func(m mapPoint) { geo.SetText(m.geo()) })
	})
	find := button("Найти", theme.SearchIcon(), func() {
		q := strings.TrimSpace(place.Text)
		if m, ok := parsePoint(q); ok {
			geo.SetText(m.geo())
			return
		}
		p.findPlace(q, func(m calendarPlace) { place.SetText(m.Label); geo.SetText(m.Geo) })
	})
	return col(border(nil, nil, nil, find, place), border(nil, nil, nil, preview, geo))
}

func (p *calendarPage) findPlace(q string, pick func(calendarPlace)) {
	if len([]rune(q)) < 3 || len(q) > 200 {
		p.d.fail(errors.New("Введите адрес или название места от трёх символов"))
		return
	}
	area := container.NewStack()
	dlg := dialog.NewCustom("Поиск места", "Отмена", sized(410, 225, area), p.d.w)
	start := func() {
		readPane(p.d, area, func() ([]calendarPlace, error) { return p.c.places(q) }, func(matches []calendarPlace) {
			list := col()
			for _, match := range matches {
				list.Add(border(nil, nil, nil, button("Выбрать", theme.ConfirmIcon(), func() { dlg.Hide(); pick(match) }), wrap(match.Label)))
				list.Add(widget.NewSeparator())
			}
			set(area, container.NewVScroll(list))
		})
	}
	set(area, col(wrap(q), wrap("Сервер Тайги передаст только введённое место сервису поиска адресов. По умолчанию используется Photon."), action("Искать адрес", theme.SearchIcon(), start)))
	dlg.Show()
}
