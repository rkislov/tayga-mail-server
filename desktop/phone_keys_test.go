package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

func TestDialPad(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	p := &phonePanel{number: input("Номер"), d: &desk{}}
	keys := phoneKeys(p.edit, false).(*container.ThemeOverride).Content.(*fyne.Container)
	if len(keys.Objects) != 12 {
		t.Fatal("missing keys")
	}
	for i, k := range "123456789*0#" {
		if keys.Objects[i].(*widget.Button).Text != string(k) {
			t.Fatal(i)
		}
	}
	for _, i := range []int{0, 10, 1} {
		test.Tap(keys.Objects[i].(*widget.Button))
	}
	if p.number.Text != "102" {
		t.Fatal(p.number.Text)
	}
	p.edit("back")
	p.edit("3")
	p.edit("#")
	if p.number.Text != "103" {
		t.Fatal(p.number.Text)
	}
	p.edit("clear")
	p.edit("+")
	p.edit("7")
	p.edit("9")
	if p.number.Text != "+79" {
		t.Fatal(p.number.Text)
	}
	p.edit("clear")
	p.edit("*")
	p.edit("4")
	p.edit("3")
	if p.number.Text != "*43" {
		t.Fatal(p.number.Text)
	}
}

func TestPhoneTones(t *testing.T) {
	got := make(chan phoneRequest, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cmd phoneRequest
		if r.Method != "POST" || r.URL.Path != api+"sip/web" || json.NewDecoder(r.Body).Decode(&cmd) != nil {
			t.Error("wrong request")
		}
		got <- cmd
		w.Write([]byte(`{"available":true,"session":"line"}`))
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := &phoneMedia{ctx: ctx}
	call := &phoneCall{ID: "first", State: "active", Direction: "outbound"}
	p := &phonePanel{media: m, mediaID: call.ID, c: newClient(ctx, nil, account{Origin: srv.URL}), state: phoneState{Call: call}, d: &desk{}}
	p.startTones(m, "line", call.ID)
	p.tone("+")
	for _, key := range "2*0#" {
		p.tone(string(key))
	}
	for _, key := range "2*0#" {
		select {
		case r := <-got:
			if r.Digit != string(key) || r.CallID != "first" || r.Session != "line" || r.Action != "dtmf" {
				t.Fatal(r)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("missing digit")
		}
	}
	call.Direction = "inbound"
	p.tone("8")
	call.Direction = "outbound"
	call.State = "ended"
	p.tone("5")
	select {
	case <-got:
		t.Fatal("sent outside active outgoing call")
	case <-time.After(50 * time.Millisecond):
	}
}

// The Fyne test canvas has no keyboard dispatcher. Route registrations
// through the same ShortcutHandler used by the desktop driver.
type keyCanvas struct {
	fyne.Canvas
	keys fyne.ShortcutHandler
}

func (c *keyCanvas) AddShortcut(sc fyne.Shortcut, handler func(fyne.Shortcut)) {
	c.keys.AddShortcut(sc, handler)
}
func (c *keyCanvas) RemoveShortcut(sc fyne.Shortcut) { c.keys.RemoveShortcut(sc) }

type keyWindow struct {
	fyne.Window
	surface *keyCanvas
}

func (w *keyWindow) Canvas() fyne.Canvas { return w.surface }
func TestPhoneShortcuts(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("phone")
	defer w.Close()
	w.Resize(fyne.NewSize(1230, 780))
	surface := &keyCanvas{Canvas: w.Canvas()}
	d := &desk{w: &keyWindow{w, surface}, v: testVault(t)}
	d.session(account{ID: "test", Email: "a@desktop.test", Origin: "https://mail.desktop.test"})
	d.shell("Телефон")
	panel := d.newPhonePanel()
	panel.state = phoneState{Available: true, Extension: "101", Transfer: true}
	panel.render()
	canvas := w.Canvas()
	send := func(k fyne.KeyName) {
		surface.keys.TypedShortcut(&desktop.CustomShortcut{KeyName: k, Modifier: fyne.KeyModifierShortcutDefault | fyne.KeyModifierShift})
	}
	send(fyne.KeyD)
	if canvas.Focused() != panel.number {
		t.Fatal("no focus")
	}
	panel.state.Call = &phoneCall{ID: "c", State: "active", Number: "102"}
	panel.media = &phoneMedia{}
	send(fyne.KeyM)
	if !panel.media.muted.Load() {
		t.Fatal("mute")
	}
	send(fyne.KeyT)
	overlay := canvas.Overlays().Top()
	if overlay == nil {
		t.Fatal("transfer")
	}
	send(fyne.KeyM)
	if !panel.media.muted.Load() {
		t.Fatal("shortcut behind dialog")
	}
	canvas.Overlays().Remove(overlay)
	panel.media = nil
	d.leave()
	canvas.Unfocus()
	send(fyne.KeyD)
	if canvas.Focused() != nil {
		t.Fatal("shortcut remained registered")
	}
	d.close()
}
