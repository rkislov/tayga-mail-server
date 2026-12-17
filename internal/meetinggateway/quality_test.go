// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"encoding/binary"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestQualityPressureAndRecovery(t *testing.T) {
	now := time.Now()
	p := new(mediaPriority)
	v := newVideoEncoder("", avcCodec, hevcCodec, "", nil)
	v.priority = p
	v.hd = true
	v.quality.capable.Store(true)
	job, lease := p.admitVideo(t.Context(), v)
	defer p.release(lease)
	checkLevel := func(at int, want videoLevel) {
		t.Helper()
		if got := v.keyBudget(now.Add(time.Duration(at) * time.Second)); got != want {
			t.Fatalf("at %d: got %d want %d", at, got, want)
		}
	}
	checkLevel(0, 0)
	v.congested(now.Add(time.Second))
	checkLevel(1, mediumHDPort)
	v.congested(now.Add(4 * time.Second))
	checkLevel(4, lowHDPort)
	checkLevel(11, lowHDPort)
	checkLevel(12, mediumHDPort)
	checkLevel(14, mediumHDPort)
	checkLevel(18, fullHDPort)
	p.protect(now.Add(19 * time.Second))
	checkLevel(19, lowHDPort)
	if job.Err() != nil || p.suspended != 0 {
		t.Fatal("suspended before reducing video")
	}
	checkLevel(29, mediumHDPort)
	checkLevel(37, fullHDPort)
	p.protect(now.Add(40 * time.Second))
	p.protect(now.Add(45 * time.Second))
	if job.Err() == nil || p.suspended != 1 {
		t.Fatal("persistent audio stall was ignored")
	}
}

func TestQualityEarlyWarning(t *testing.T) {
	now := time.Now()
	p := new(mediaPriority)
	v := newVideoEncoder("", hevcCodec, avcCodec, "baseline", nil)
	v.priority = p
	v.hd = true
	v.quality.capable.Store(true)
	job, lease := p.admitVideo(t.Context(), v)
	defer p.release(lease)
	w := voiceWatch{last: now}
	for i := 1; i <= 2; i++ {
		at := now.Add(time.Duration(i) * 45 * time.Millisecond)
		w.observe(p, at, at, frameTime)
		got := v.keyBudget(at)
		if got != videoLevel(i-1) || job.Err() != nil {
			t.Fatalf("unnecessary interruption, warning=%d level=%d", i, got)
		}
	}
	v.quality.capable.Store(false)
	if v.keyBudget(now.Add(time.Second)) != fullHDPort {
		t.Fatal("sent adaptive quality to legacy worker")
	}
	p.protect(now.Add(time.Second))
	if job.Err() == nil {
		t.Fatal("legacy worker did not fall back to suspension")
	}
}

func TestAudioInitialReserve(t *testing.T) {
	lane := &voiceLane{pcm: make(chan voiceFrame, 9), prime: 3}
	m := voiceMixer{inputs: map[*voiceLane]bool{lane: true}}
	lane.push(voiceFrame{123})
	out := []int32{0}
	for range 3 {
		m.sum(out)
	}
	if out[0] != 0 {
		t.Fatal("no initial jitter reserve")
	}
	m.sum(out)
	if out[0] != 123 {
		t.Fatal("lost short voice packet")
	}
	m.sum(out)
	lane.push(voiceFrame{21})
	m.sum(out)
	if out[0] != 144 {
		t.Fatal("unnecessary re-priming after silence")
	}
}

func TestQualityJobHeader(t *testing.T) {
	for _, test := range []struct {
		length          uint32
		adaptive, valid bool
	}{
		{0, false, true}, {maxVideoBytes, false, true}, {maxVideoBytes + 1, true, false},
		{1<<30 | 23, true, true}, {2<<30 | 24, true, true}, {1<<30 | 23, false, false},
		{2 << 30, true, false}, {3<<30 | 5, true, false}, {2<<30 | maxVideoBytes + 1, true, false},
	} {
		var header [8]byte
		binary.BigEndian.PutUint32(header[:4], test.length)
		size, level, err := decodeJobHeader(header, test.adaptive)
		if (err == nil) != test.valid || err == nil && size|uint32(level)<<30 != test.length {
			t.Fatalf("invalid frame acceptance %+v", test)
		}
	}
}

func TestQualityProfiles(t *testing.T) {
	v := newVideoEncoder("", hevcCodec, avcCodec, "baseline", nil)
	v.hd = true
	for i, level := range hdLevels {
		v.accelerator = ""
		v.hwDecode = false
		v.level = videoLevel(i)
		v.scaleVT = false
		args := strings.Join(v.args(1234, 10), " ")
		if !strings.Contains(args, "-vf scale="+level.size+":") || !strings.Contains(args, "-b:v "+level.bitrate+" -maxrate "+level.peak) || !strings.Contains(args, "-fps_mode passthrough") {
			t.Fatal(args)
		}
		v.accelerator = "videotoolbox"
		v.hwDecode, v.scaleVT = true, true
		if !strings.Contains(strings.Join(v.args(1234, 10), " "), "scale_vt=w="+level.w+":h="+level.h+",") {
			t.Fatal("VT scale dimensions")
		}
	}
	v.hd = false
	if strings.Contains(strings.Join(v.args(1234, 10), " "), "scale_vt=") {
		t.Fatal("adapted SD")
	}
}

func TestAudioDSPShutdown(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	m := &meeting{server: new(Server)}
	m.server.dsp.start(ctx)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			n := 0
			do := m.codec(func() { n++ })
			for range 100 {
				do()
			}
			if n != 100 {
				t.Error("lost codec work at shutdown")
			}
		})
	}
	stop()
	wg.Wait()
	m.server.dsp.wg.Wait()
}
