package main

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

func TestPrimaryAndSecondaryRows(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("Тайга")
	defer w.Close()
	w.SetPadded(false)
	w.Resize(fyne.NewSize(600, 380))
	w.Show()
	mail := mailList(func() []message { return []message{{Subject: "Первая"}, {Subject: "Вторая"}} }, false)
	chat := clickableList(func() int { return 2 }, func() obj { return newChatRow() }, func(i int, o obj) { o.(*chatRow).name.SetText(fmt.Sprint(i)) })
	folders := folderList([]mailbox{{Name: "Первая"}, {Name: "Вторая"}})
	records := recordList([]entryRow{{title: "Первое"}, {title: "Второе"}}).(*widget.List)
	for name, list := range map[string]*widget.List{"mail": mail, "folders": folders, "chat": chat, "records": records} {
		var selected []int
		list.OnSelected = func(i int) { selected = append(selected, i) }
		w.SetContent(list)
		o := list.CreateItem()
		tappable, ok := o.(fyne.Tappable)
		if !ok {
			t.Fatalf("%s consumes primary click", name)
		}
		for _, i := range []int{1, 0} {
			list.UpdateItem(i, o)
			right := false
			o.(interface{ clicks() *listClicks }).clicks().menu = func(fyne.Position) { right = true }
			before := len(selected)
			test.TapSecondary(o.(fyne.SecondaryTappable))
			if !right || len(selected) != before {
				t.Fatal(name, "secondary selected a row")
			}
			test.Tap(tappable)
			if len(selected) != before+1 || selected[before] != i {
				t.Fatal(name, selected)
			}
		}
		test.TapCanvas(w.Canvas(), fyne.NewPos(90, o.MinSize().Height+15))
		if len(selected) != 3 || selected[2] != 1 {
			t.Fatal(name, selected)
		}
	}
}

func TestCalendarMapPoint(t *testing.T) {
	for _, s := range []string{"-91;0", "47;181", "NaN;12", "12;Inf", "", "a;b", "0;1;2", "90", "1,0,2,0"} {
		if _, ok := parsePoint(s); ok {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"55.75;37.62", "55,75;37,62", "55.75, 37.62"} {
		m, ok := parsePoint(s)
		if !ok || m.geo() != "55.750000;37.620000" {
			t.Fatal(s, m)
		}
		next := m.move(15, 100, -50)
		x, y := m.pixels(15)
		u, v := next.pixels(15)
		if math.Abs(u-x-100) > 0.001 || math.Abs(v-y+50) > 0.001 {
			t.Fatal(x, y, u, v)
		}
	}
}
func TestCalendarMapSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != calAPI+"places" || r.URL.Query().Get("q") != "Парк & музей" || len(r.URL.Query()) != 1 {
			t.Error("wrong query")
		}
		fmt.Fprint(w, `{"places":[{"label":"Парк","geo":"55.75;37.62"},{"label":"Ошибка","geo":"91;3"}]}`)
	}))
	defer server.Close()
	c := newClient(t.Context(), nil, account{Origin: server.URL, Tokens: tokens{Access: "test"}})
	results, e := c.places("Парк & музей")
	if e != nil || len(results) != 1 || results[0].Label != "Парк" {
		t.Fatal(results, e)
	}
	a := test.NewApp()
	defer a.Quit()
	place, geo := input(""), input("")
	p := &calendarPage{}
	p.locationEditor(place, geo)
	place.SetText(results[0].Label)
	geo.SetText(results[0].Geo)
	place.SetText("Другой адрес")
	if geo.Text != "" {
		t.Fatal("stale pin")
	}
}

type mapTransport func(*http.Request) (*http.Response, error)

func (f mapTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestMapSnapshotPrivacy(t *testing.T) {
	c := newClient(t.Context(), testVault(t), account{Origin: "https://private.test", Tokens: tokens{Access: "sensitive"}})
	calls := 0
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 256, 256)))
	c.http.Transport = mapTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "tile.openstreetmap.org" || r.URL.RawQuery != "" || r.URL.Scheme != "https" || !strings.HasPrefix(r.URL.Path, "/16/") || r.Header.Get("Authorization")+r.Header.Get("Cookie")+r.Referer() != "" {
			t.Fatal("unexpected map request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(buf.Bytes()))}, nil
	})
	point := mapPoint{0, 179.99999}
	pic, e := c.mapSnapshot(t.Context(), point, 16)
	if e != nil || calls < 2 || calls > 6 {
		t.Fatal(e, calls)
	}
	red, green, _, _ := pic.At(mapWidth/2+6, mapHeight/2).RGBA()
	if red <= green {
		t.Fatal("missing pin")
	}
	first := calls
	if _, e = c.mapSnapshot(t.Context(), point, 16); e != nil || calls != first {
		t.Fatal("cache", e, calls)
	}
	if _, e = decodeTile([]byte("<html>")); e == nil {
		t.Fatal("invalid image accepted")
	}
}
func TestCalendarPublicMap(t *testing.T) {
	dir := os.Getenv("TAYGA_DESKTOP_PUBLIC_MAP")
	if dir == "" {
		t.Skip("optional public landmark check")
	}
	c := newClient(t.Context(), testVault(t), account{})
	pic, e := c.mapSnapshot(t.Context(), mapPoint{55.75393, 37.62079}, 16)
	if e != nil {
		t.Fatal(e)
	}
	f, e := os.Create(filepath.Join(dir, "landmark.png"))
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if e = png.Encode(f, pic); e != nil {
		t.Fatal(e)
	}
}
