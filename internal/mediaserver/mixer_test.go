// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

func TestMeetingSpeakerStability(t *testing.T) {
	r := new(conference)
	a, b := &peer{id: "A", slot: 0}, &peer{id: "B", slot: 1}
	routes := &routeTable{stages: []*peer{a, b}}
	r.routes.Store(routes)
	now := time.Now()
	tick := func(n int, first, second int16, want string) {
		t.Helper()
		for range n {
			var f1, f2 voiceFrame
			for i := range voiceSamples {
				f1[i], f2[i] = first, second
			}
			a.voice.enqueue(f1[:])
			b.voice.enqueue(f2[:])
			r.mix.tick(now, routes)
			now = now.Add(voicePeriod)
		}
		if got := r.activeSpeaker(a); got != want {
			t.Fatalf("speaker after %d frames: got %q want %q", n, got, want)
		}
	}
	tick(1, 27000, 5, "")
	tick(4, 0, 50, "")
	tick(5, 5000, 0, "A")
	tick(8, 5000, 16000, "A")
	tick(42, 0, 7000, "B")
	tick(50, 0, 0, "B")
	tick(45, 0, 0, "")
	tick(5, 0, 5000, "B")
	routes.stages[1] = &peer{id: "new", slot: 1}
	if got := r.activeSpeaker(a); got != "" {
		t.Fatal("recycled speaker", got)
	}
}

func TestMeetingMixMinusAndChannels(t *testing.T) {
	var g voiceGroup
	a, b := &peer{slot: 0}, &peer{slot: 1}
	routes := &routeTable{stages: []*peer{a, b}, mixTargets: []*peer{b}}
	a.voice.channels = meetingmedia.AudioChannels{Send: 513, Listen: 513}
	b.voice.channels = meetingmedia.AudioChannels{Send: 512, Listen: 1}
	for _, p := range routes.stages {
		p.voice.energy = 1000
		p.voice.frame = new(voiceFrame)
		p.voice.frame[0], p.voice.frame[1] = 30000, -30000
	}
	g.prepare(time.Now(), routes, 513)
	if g.count != 2 || g.sum[0] != 60000 {
		t.Fatal("duplicate or clipped source")
	}
	var e voiceEncoder
	sample := func(i int) int16 { return int16(binary.LittleEndian.Uint16(e.pcm[i*2:])) }
	if len(e.encode(&g.sum, a.voice.frame)) == 0 || sample(0) != 30000 || sample(1) != -30000 {
		t.Fatal("mix-minus must precede clipping")
	}
	if len(e.encode(&g.sum, nil)) == 0 || sample(0) != 32767 || sample(1) != -32768 {
		t.Fatal("saturation failed")
	}
	g.prepare(time.Now(), routes, 1)
	if g.count != 1 || g.sum[0] != 30000 {
		t.Fatal("wrong first channel")
	}
	g.prepare(time.Now(), routes, 0)
	if g.count != 0 || g.sum[0] != 0 {
		t.Fatal("zero mask leaked sound")
	}
	var v voiceInput
	for i := range 10 {
		frame := voiceFrame{int16(i)}
		v.enqueue(frame[:])
	}
	v.take()
	if v.frame[0] != 4 || len(v.queue) != 5*voiceSamples {
		t.Fatal("jitter queue retained stale audio")
	}
}
