package main

import (
	"context"
	"errors"
	"image"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestMeetingTransportLossCancelsCapture(t *testing.T) {
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	m := &conference{pc: pc}
	ctx, cancel := m.monitor(t.Context())
	defer cancel(nil)
	if err = pc.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		if !errors.Is(context.Cause(ctx), lostMedia) {
			t.Fatal(context.Cause(ctx))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("capture still active after transport closure")
	}
}

func TestMeetingCancelPendingRequest(t *testing.T) {
	const room = "tms-0123456789abcdef0123456789abcdef"
	for _, path := range []string{"join", "state"} {
		t.Run(path, func(t *testing.T) {
			entered := make(chan struct{})
			stop := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-stop:
				case <-r.Context().Done():
				}
			}))
			defer srv.Close()
			defer close(stop)
			c := newClient(t.Context(), nil, account{Origin: srv.URL})
			ctx, cancel := context.WithCancel(c.ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				if path == "join" {
					_, err := c.connect(ctx, room)
					done <- err
					return
				}
				m := &conference{c: c, path: "/test"}
				_, err := m.pollState(ctx)
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("no request")
			}
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("canceled request succeeded")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("media request ignored cancellation")
			}
			if c.ctx.Err() != nil {
				t.Fatal("account canceled with meeting")
			}
		})
	}
}

func TestMeetingSlotReuse(t *testing.T) {
	m := &conference{}
	frame := image.NewYCbCr(image.Rect(0, 0, 8, 8), image.YCbCrSubsampleRatio420)
	for slot := range 2 {
		m.frames.put(stream{slot, false}, frame)
		m.frames.put(stream{slot, true}, frame)
		m.audio.push(slot, []int16{123, 456})
	}
	before := []participant{{Slot: 0, ID: "old", Mic: true, Camera: true, Screen: true}, {Slot: 1, ID: "stable", Mic: true, Camera: true, Screen: true}}
	after := []participant{{Slot: 0, ID: "new", Mic: true, Camera: true, Screen: true}, before[1]}
	focus := m.reconcile(before, after, stream{0, true})
	if focus.slot != -1 || m.frames.get(stream{0, false}) != nil || m.frames.get(stream{0, true}) != nil || len(m.audio.queue[0]) > 0 {
		t.Fatal("previous participant still visible or audible")
	}
	if m.frames.get(stream{1, false}) == nil || len(m.audio.queue[1]) == 0 {
		t.Fatal("unrelated participant lost")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m.frames.store(ctx, stream{0, false}, frame)
	if m.frames.get(stream{0, false}) != nil {
		t.Fatal("late local preview leaked after cancellation")
	}
}
