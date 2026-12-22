package main

import (
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestPhoneStatusAndConflict(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") != "Bearer test" || r.URL.Path != api+"sip/web" || r.URL.RawQuery != "" {
			t.Error("wrong endpoint")
		}
		switch requests {
		case 1:
			if r.Method != "GET" {
				t.Error("must not start on open")
			}
			w.Write([]byte(`{"available":false}`))
		case 2:
			w.WriteHeader(409)
		case 3:
			w.Write([]byte(`{"available":true,"session":"other"}`))
		default:
			t.Error("unexpected retry")
		}
	}))
	defer srv.Close()
	c := newClient(t.Context(), nil, account{Origin: srv.URL, Tokens: tokens{Access: "test"}})
	if s, err := c.phoneCommand(t.Context(), phoneRequest{Action: "status"}); err != nil || s.Available {
		t.Fatal(s, err)
	}
	if _, err := c.phoneCommand(t.Context(), phoneRequest{Action: "start"}); err != statusError(409) {
		t.Fatal(err)
	}
	if _, err := c.phoneCommand(t.Context(), phoneRequest{Action: "status", Session: "own"}); err != statusError(404) {
		t.Fatal(err)
	}
}

func TestPhoneHistory(t *testing.T) {
	r := phoneRecord{From: "101", To: "102", CalleeID: "me", Status: 486}
	if e := r.entry("me"); e.Extension != "101" || !strings.Contains(e.Email, "486") {
		t.Fatal(e)
	}
	if e := r.entry("other"); e.Extension != "102" {
		t.Fatal(e)
	}
	r.Direction = "inbound"
	r.CalleeID = ""
	if e := r.entry("me"); e.Extension != "101" {
		t.Fatal(e)
	}
}

// Explicitly opt in to an isolated loopback server without trunks. Neither
// microphone nor speakers are opened. Audio is generated and checked in RAM.
func TestPhoneLoopback(t *testing.T) {
	if os.Getenv("TAYGA_DESKTOP_PHONE_FIXTURE") != "1" {
		t.Skip("requires local SIP fixture")
	}
	ctx := t.Context()
	command := func(c *client, r phoneRequest) phoneState {
		t.Helper()
		s, err := c.phoneCommand(ctx, r)
		if err != nil {
			t.Fatal(r.Action, err)
		}
		return s
	}
	setup := func(name string) (*client, string, *phoneMedia, string) {
		c := newClient(ctx, testVault(t), account{Origin: "http://127.0.0.1:38962"})
		if _, err := c.login(name+"@desktop.test", "demo-local-only", "", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := c.verify(); err != nil {
			t.Fatal(err)
		}
		if !command(c, phoneRequest{Action: "status"}).Available {
			t.Fatal("unavailable")
		}
		s := command(c, phoneRequest{Action: "start", AcceptTransfer: true})
		if s.Session == "" {
			t.Fatal("no session")
		}
		deferStop := func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			c.phoneCommand(stopCtx, phoneRequest{Action: "stop", Session: s.Session})
		}
		t.Cleanup(deferStop)
		if _, err := c.phoneCommand(ctx, phoneRequest{Action: "start"}); err != statusError(409) {
			t.Fatal("conflict", err)
		}
		m, err := newPhoneMedia(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.close)
		offer, err := m.offer()
		if err != nil {
			t.Fatal(err)
		}
		return c, s.Session, m, offer
	}
	a, sa, ma, oa := setup("anna")
	b, sb, mb, ob := setup("boris")
	var entries struct{ Entries []phoneEntry }
	if err := a.get(api+"sip/directory", &entries); err != nil || len(entries.Entries) < 2 {
		t.Fatal("directory", err)
	}
	wait := func(c *client, session, state string) *phoneCall {
		for range 120 {
			s := command(c, phoneRequest{Action: "status", Session: session})
			if s.Call != nil && s.Call.State == state {
				return s.Call
			}
			time.Sleep(40 * time.Millisecond)
		}
		t.Fatal("missing", state)
		return nil
	}
	accept := func(m *phoneMedia, s phoneState) {
		if err := m.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: s.Answer}); err != nil {
			t.Fatal(err)
		}
	}
	accept(ma, command(a, phoneRequest{Action: "dial", Number: "102", Session: sa, Offer: oa}))
	incoming := wait(b, sb, "ringing")
	accept(mb, command(b, phoneRequest{Action: "answer", Session: sb, CallID: incoming.ID, Offer: ob}))
	active := wait(a, sa, "active")
	wait(b, sb, "active")
	ma.live.Store(true)
	mb.live.Store(true)
	pcm := make([]byte, 640)
	for i := 0; i < len(pcm); i += 2 {
		binary.LittleEndian.PutUint16(pcm[i:], 8000)
	}
	hasSignal := func(m *phoneMedia) bool {
		m.mix.mu.Lock()
		defer m.mix.mu.Unlock()
		for _, v := range m.mix.queue[0] {
			if v > 7000 {
				return true
			}
		}
		return false
	}
	for range 200 {
		if err := ma.send(pcm); err != nil {
			t.Fatal(err)
		}
		if err := mb.send(pcm); err != nil {
			t.Fatal(err)
		}
		if hasSignal(ma) && hasSignal(mb) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !hasSignal(ma) || !hasSignal(mb) {
		t.Fatal("missing audio", ma.pc.ConnectionState(), mb.pc.ConnectionState())
	}
	ma.muted.Store(true)
	for range 48 {
		ma.send(pcm)
		time.Sleep(20 * time.Millisecond)
	}
	if hasSignal(mb) {
		t.Fatal("mute failed")
	}
	third, sc, mc, oc := setup("maria")
	if _, err := a.phoneCommand(ctx, phoneRequest{Action: "transfer", Number: "777", CallID: active.ID, Session: sa}); err != statusError(409) {
		t.Fatal("unassigned", err)
	}
	wait(a, sa, "active")
	command(a, phoneRequest{Action: "transfer", Number: "103", CallID: active.ID, Session: sa})
	incoming3 := wait(third, sc, "ringing")
	accept(mc, command(third, phoneRequest{Action: "answer", Session: sc, CallID: incoming3.ID, Offer: oc}))
	if peer := wait(b, sb, "active"); peer.Number != "103" || peer.ID != incoming.ID {
		t.Fatal("bad transfer", peer)
	}
	wait(third, sc, "active")
	mc.live.Store(true)
	for range 200 {
		mb.send(pcm)
		mc.send(pcm)
		if hasSignal(mb) && hasSignal(mc) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !hasSignal(mb) || !hasSignal(mc) {
		t.Fatal("no sound after transfer")
	}
	command(b, phoneRequest{Action: "hangup", Session: sb, CallID: incoming.ID})
	wait(third, sc, "ended")
	wait(a, sa, "ended")
	wait(b, sb, "ended")
	var log struct{ Calls []phoneRecord }
	if err := a.get(api+"sip/calls", &log); err != nil || len(log.Calls) == 0 || log.Calls[0].To != "102" {
		t.Fatal("history", err)
	}
	command(a, phoneRequest{Action: "stop", Session: sa})
	command(b, phoneRequest{Action: "stop", Session: sb})
}
