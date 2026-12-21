// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCaptionFIFO(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run := &captionRun{frames: make(chan captionFrame, 3), ctx: ctx, cancel: cancel}
	for i := range 3 {
		run.enqueue(captionFrame{at: time.Now().Add(-10 * time.Second), tracks: []captionTrack{{pcm: voiceFrame{int16(i)}}}})
	}
	if ctx.Err() != nil {
		t.Fatal("cancelled before full")
	}
	run.enqueue(captionFrame{})
	if ctx.Err() == nil {
		t.Fatal("silently dropped audio")
	}
	for i := range 3 {
		if (<-run.frames).tracks[0].pcm[0] != int16(i) {
			t.Fatal("reordered audio")
		}
	}
}

func TestCaptionDraftsAndTranscript(t *testing.T) {
	q := newCaptionDelivery()
	push := func(ms int64, lang, text string, final bool) {
		if !q.put(captionResult{Millis: ms, Speaker: "a", Lines: map[string]string{lang: text}, Final: final}) {
			t.Fatal("overflow")
		}
	}
	for range 500 {
		push(0, "ru", "draft", false)
	}
	push(0, "en", "translation", false)
	push(0, "ru", "first", true)
	push(500, "ru", "second", true)
	push(600, "ru", "draft", false)
	push(600, "ru", "latest", false)
	for _, want := range []string{"first", "second"} {
		v, ok := q.take()
		if !ok || !v.Final || v.Lines["ru"] != want {
			t.Fatalf("lost or reordered final %#v", v)
		}
	}
	texts := map[string]string{}
	for range 2 {
		v, ok := q.take()
		if !ok || v.Final {
			t.Fatal("missing draft")
		}
		for lang, text := range v.Lines {
			texts[lang] = text
		}
	}
	if texts["ru"] != "latest" || texts["en"] != "translation" {
		t.Fatal(texts)
	}
	if _, ok := q.take(); ok {
		t.Fatal("superseded draft")
	}
}

func TestCaptionNodePolicy(t *testing.T) {
	for _, spec := range []string{"unix:///one?rooms=0", "unix:///one?rooms=251", "unix:///one?rooms=1,unix:///one?rooms=2", "tls://localhost:5000?x", "tcp://localhost:9000", "unix://relative", "tls://localhost:8080", "unix:///foo,unix:///foo", "unix:///foo/../bar"} {
		if _, err := newCaptionPool(Options{CaptionNodes: spec}); err == nil {
			t.Fatal("invalid node accepted", spec)
		}
	}
	a, b := &speechNode{limit: 2}, &speechNode{limit: 2}
	c := &speechCluster{nodes: []*speechNode{a, b}}
	if c.reserve(nil) != a || c.reserve(nil) != b {
		t.Fatal("failed to reserve pending slots")
	}
	a.latency = 500 * time.Millisecond
	if c.reserve(nil) != b || c.reserve(nil) != a || c.reserve(nil) != nil {
		t.Fatal("load or cap ignored")
	}
}

func TestCaptionNodeRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires unix socket")
	}
	dir := t.TempDir()
	socket := filepath.Join(dir, "ok")
	if len(socket) > 100 {
		t.Skip("temporary path exceeds unix socket limit")
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		fmt.Fprintln(conn, "ready ru 1")
		_, _ = io.Copy(io.Discard, conn)
	}()
	p, err := newCaptionPool(Options{CaptionNodes: strings.Join([]string{"unix://" + filepath.Join(dir, "absent"), "unix://" + socket}, ","), CaptionRooms: 2})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	worker, release := p.acquire(ctx)
	if worker == nil {
		t.Fatal("no retry on second node")
	}
	a, b := p.cluster.nodes[0], p.cluster.nodes[1]
	if a.active != 0 || a.retry.IsZero() || b.active != 1 || b.limit != 1 {
		t.Fatal("wrong node load")
	}
	if p.cluster.reserve(nil) != nil {
		t.Fatal("capacity or backoff ignored")
	}
	cancel()
	release()
	release()
	if b.active != 0 || !b.retry.IsZero() {
		t.Fatal("normal release marked unhealthy")
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("socket leak")
	}
}

func TestCaptionInitialQuotas(t *testing.T) {
	pool, err := newCaptionPool(Options{CaptionNodes: "unix:///fast?rooms=110,unix:///small?rooms=15", CaptionRooms: 250})
	if err != nil {
		t.Fatal(err)
	}
	c := pool.cluster
	for range 50 {
		if c.reserve(nil) == nil {
			t.Fatal("insufficient slots")
		}
	}
	if c.nodes[0].active != 44 || c.nodes[1].active != 6 {
		t.Fatalf("unbalanced reservations: %d / %d", c.nodes[0].active, c.nodes[1].active)
	}
}

func TestCaptionFanoutBackpressure(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q := newCaptionDelivery()
	blocked := make(chan struct{})
	out := make(chan captionResult)
	go q.deliver(ctx, func(v captionResult) {
		select {
		case out <- v:
		case <-ctx.Done():
		}
	})
	put := func(i int64, final bool) bool {
		return q.put(captionResult{Speaker: "mic", Millis: i, Final: final, Lines: map[string]string{"ru": "spoken"}, Vector: []float32{1}})
	}
	if !put(0, false) {
		t.Fatal("empty delivery queue")
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-out:
			close(blocked)
		}
	}()
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("no wakeup")
	}
	for i := range 128 {
		if !put(int64(i), false) || !put(int64(i), true) {
			t.Fatal("reader stalled transcription")
		}
	}
	var next int64
	timeout := time.After(2 * time.Second)
	for next < 128 {
		select {
		case line := <-out:
			if len(line.Vector) > 0 {
				t.Fatal("speaker embedding exposed")
			}
			if line.Final {
				if line.Millis != next {
					t.Fatal("lost or reordered transcript line")
				}
				next++
			}
		case <-timeout:
			t.Fatal("final lines not delivered")
		}
	}
}

func TestCaptionDeliveryBound(t *testing.T) {
	q := newCaptionDelivery()
	for i := range 256 {
		if !q.put(captionResult{Millis: int64(i), Final: true}) {
			t.Fatal("early overflow")
		}
	}
	if q.put(captionResult{Final: true}) {
		t.Fatal("unbounded final queue")
	}
	if v, _ := q.take(); v.Millis != 0 {
		t.Fatal("oldest final was evicted")
	}
}

func TestCaptionDiscontinuity(t *testing.T) {
	q := newCaptionDelivery()
	for _, line := range []captionResult{
		{Speaker: "first", Millis: 10, Final: true, Lines: map[string]string{"ru": "до"}},
		{Speaker: "first", Millis: 200, Lines: map[string]string{"ru": "черновик"}},
		{Speaker: "second", Millis: 220, Lines: map[string]string{"en": "draft"}},
		{Millis: 300, GapMS: 1400, Final: true},
		{Speaker: "second", Millis: 1800, Lines: map[string]string{"ru": "после"}},
	} {
		if !q.put(line) {
			t.Fatal("enqueue failed")
		}
	}
	for _, want := range []int64{10, 300, 1800} {
		got, ok := q.take()
		if !ok || got.Millis != want || (want == 300 && (got.GapMS != 1400 || !got.Final)) {
			t.Fatal(want, got)
		}
	}
	if _, ok := q.take(); ok {
		t.Fatal("stale draft after transcript gap")
	}
}
