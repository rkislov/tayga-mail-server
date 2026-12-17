// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"
)

func TestAdaptiveDistribution(t *testing.T) {
	now := time.Now()
	a := &videoNode{TranscodeNode: TranscodeNode{Streams: 10, Direction: "encode", PreferredOutput: "h265"}, active: 5}
	b := &videoNode{TranscodeNode: TranscodeNode{Streams: 10, Direction: "encode"}, active: 8}
	dec := &videoNode{TranscodeNode: TranscodeNode{Streams: 10, Direction: "decode"}}
	p := &videoPool{nodes: []*videoNode{a, dec, b}}
	stream := streamFeedback{pool: p, node: a}
	ack := func(lag time.Duration, depth int) {
		stream.ack(pendingFrame{sent: now.Add(-lag)}, depth, now, hevcCodec)
	}
	ack(time.Second, 10)
	for range 3 {
		now = now.Add(time.Second)
		ack(700*time.Millisecond, 0) // sparse source, no backlog
	}
	if a.pressure(now) != 0 || a.capacity(now) != 10 || stream.target != nil {
		t.Fatal("sparse camera degraded worker")
	}
	for i := range 40 {
		now = now.Add(50 * time.Millisecond)
		ack(700*time.Millisecond, 16)
		if i == 19 {
			if stream.target != nil || a.capacity(now) != 10 {
				t.Fatal("single slow interval triggered a move")
			}
			if dst := p.choose(hevcCodec, nil, now, newStream); dst != b {
				t.Fatal("queue pressure ignored")
			} else {
				p.release(dst, 0, false)
			}
		}
	}
	if stream.target != b || b.active != 9 || a.capacity(now) != 4 || a.performance.moves != 1 || a.performance.reductions != 1 {
		t.Fatalf("migration %+v", a.performance)
	}
	other := streamFeedback{pool: p, node: a, since: now.Add(-time.Second), slow: 2}
	other.ack(pendingFrame{sent: now.Add(-time.Second)}, 12, now, hevcCodec)
	if other.target != nil || a.capacity(now) != 4 {
		t.Fatal("correlated reports caused concurrent migration")
	}
	if p.choose(hevcCodec, map[*videoNode]bool{b: true}, now, newStream) != nil {
		t.Fatal("exceeded reduced capacity")
	}
	p.release(stream.target, 0, false)
	if a.capacity(now.Add(4*time.Second)) != 5 || a.capacity(now.Add(6*time.Second)) != 6 || a.capacity(now.Add(time.Minute)) != 10 || a.pressure(now.Add(time.Minute)) != 0 {
		t.Fatal("capacity did not recover gradually")
	}
}

func TestAdaptiveSteadyBuffer(t *testing.T) {
	now := time.Now()
	a := &videoNode{TranscodeNode: TranscodeNode{Streams: 6}, active: 4}
	b := &videoNode{TranscodeNode: TranscodeNode{Streams: 4}}
	p := &videoPool{nodes: []*videoNode{a, b}}
	f := streamFeedback{pool: p, node: a}
	for range 100 {
		now = now.Add(time.Second / 30)
		f.ack(pendingFrame{sent: now.Add(-450 * time.Millisecond)}, 13, now, avcCodec)
	}
	if f.target != nil || a.performance.reductions != 0 || a.pressure(now) == 0 {
		t.Fatal("mistook stable buffering for a throughput deficit")
	}
	if p.choose(avcCodec, nil, now, newStream) != b {
		t.Fatal("ignored better destination for new calls")
	}
}

func TestAdaptivePausedCamera(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &videoNode{TranscodeNode: TranscodeNode{Streams: 6, Direction: "encode"}, active: 4,
			performance: nodePerformance{limit: 3, nextProbe: time.Now().Add(time.Minute)}}
		p := &videoPool{nodes: []*videoNode{n}}
		if p.acquire(hevcCodec, nil, false) != nil || p.acquire(vp8Codec, nil, true) != nil {
			t.Fatal("bypassed limit or direction")
		}
		if p.acquire(hevcCodec, nil, true) != n || p.acquire(hevcCodec, nil, true) != nil {
			t.Fatal("unpaced resume")
		}
		time.Sleep(2 * time.Second)
		if p.acquire(hevcCodec, nil, true) != n {
			t.Fatal("failed to restore existing stream")
		}
		time.Sleep(2 * time.Second)
		if p.acquire(hevcCodec, nil, true) != nil || n.active != 6 {
			t.Fatal("exceeded absolute capacity")
		}
	})
}

func TestAdaptiveNoSpare(t *testing.T) {
	now := time.Now()
	a := &videoNode{TranscodeNode: TranscodeNode{Streams: 1}, active: 1}
	b := &videoNode{TranscodeNode: TranscodeNode{Streams: 2}, performance: nodePerformance{updated: now, delay: 500 * time.Millisecond, backlog: 8}}
	c := &videoNode{TranscodeNode: TranscodeNode{Streams: 2}, retry: now.Add(time.Second)}
	p := &videoPool{nodes: []*videoNode{a, b, c}}
	f := streamFeedback{pool: p, node: a, since: now.Add(-time.Second), slow: 1}
	f.ack(pendingFrame{sent: now.Add(-time.Second)}, 9, now, avcCodec)
	if f.target != nil || a.active != 1 || b.active+c.active != 0 {
		t.Fatal("moved to unavailable or slow node")
	}
}

func TestPriorityAudioDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := new(mediaPriority)
		var jobs []*videoLease
		var calls []context.Context
		for range 6 {
			ctx, job := p.acquire(t.Context())
			jobs = append(jobs, job)
			calls = append(calls, ctx)
			defer p.release(job)
		}
		var w voiceWatch
		step := func(delay time.Duration) {
			due := time.Now().Add(frameTime)
			time.Sleep(frameTime + delay)
			w.observe(p, due, time.Now(), frameTime)
		}
		step(0)
		step(40 * time.Millisecond)
		step(0)
		if p.cuts != 0 {
			t.Fatal("one brief stall suspended video")
		}
		step(40 * time.Millisecond)
		p.protect(time.Now())
		if p.cuts != 1 || p.suspended != 2 || len(p.jobs) != 4 || calls[3].Err() != nil || calls[4].Err() == nil || calls[5].Err() == nil {
			t.Fatal("invalid shedding")
		}
		p.release(jobs[5])
		if _, job := p.acquire(t.Context()); job != nil {
			t.Fatal("no quiet period")
		}
		time.Sleep(3 * time.Second)
		_, job := p.acquire(t.Context())
		if job == nil {
			t.Fatal("no resumption")
		}
		defer p.release(job)
		if _, extra := p.acquire(t.Context()); extra != nil {
			t.Fatal("simultaneous restart")
		}
		step(125 * time.Millisecond)
		if p.cuts != 2 {
			t.Fatal("missed severe stall")
		}
	})
}

func TestPriorityNoRestartBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := new(mediaPriority)
		p.protect(time.Now())
		time.Sleep(3 * time.Second)
		for range 12 {
			_, first := p.acquire(t.Context())
			_, extra := p.acquire(t.Context())
			if first == nil || extra != nil {
				t.Fatal("unpaced burst while cameras still waiting")
			}
			p.release(first)
			time.Sleep(500 * time.Millisecond)
		}
		time.Sleep(3 * time.Second)
		for range 2 {
			_, job := p.acquire(t.Context())
			if job == nil {
				t.Fatal("idle gateway still throttled")
			}
			p.release(job)
		}
	})
}

func TestPriorityBusyWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := newVideoEncoder("", avcCodec, hevcCodec, "", nil)
		v.priority = new(mediaPriority)
		v.pool = new(videoPool)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- v.run(ctx, func(*rtp.Packet) error { return nil }) }()
		key := accessUnit{payload: []byte{0, 0, 1, 0x65}}
		v.enqueue(key)
		synctest.Wait()
		v.enqueue(key)
		time.Sleep(time.Second)
		v.enqueue(accessUnit{payload: []byte{0, 0, 1, 0x41}})
		synctest.Wait()
		if v.priority.retries != 1 {
			t.Fatal("replayed stale key or delta")
		}
		v.enqueue(key)
		synctest.Wait()
		if v.priority.retries != 2 || len(v.priority.jobs) != 0 {
			t.Fatal("missing fresh-key retry or leaked lease")
		}
		cancel()
		if err := <-done; err != context.Canceled {
			t.Fatal(err)
		}
	})
}

func TestPriorityPlaybackStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src, dst := net.Pipe()
		defer src.Close()
		defer dst.Close()
		m := &meeting{server: new(Server), trunk: &trunkMedia{audio: &rtpStream{conn: dst}}}
		video, job := m.server.priority.acquire(t.Context())
		defer m.server.priority.release(job)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- m.playVoice(ctx) }()
		// Hold the first real G.711 write long enough to miss several ticks.
		time.Sleep(160 * time.Millisecond)
		var data [172]byte
		for range 4 {
			if n, err := src.Read(data[:]); err != nil || n != len(data) {
				t.Fatal(n, err)
			}
		}
		if video.Err() == nil || ctx.Err() != nil {
			t.Fatal("video still running or voice dropped")
		}
		cancel()
		src.Close()
		<-done
	})
}

func TestPriorityVoiceQueue(t *testing.T) {
	lane := voiceLane{pcm: make(chan voiceFrame, 2)}
	for i := range 4 {
		lane.push(voiceFrame{int16(i)})
	}
	if (<-lane.pcm)[0] != 2 || (<-lane.pcm)[0] != 3 {
		t.Fatal("retained stale voice")
	}
}
