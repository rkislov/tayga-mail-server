// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"encoding/binary"
	"sync/atomic"
	"time"
)

// Keep one output picture per input and the original 90 kHz clock, even
// when the pixel and bitrate budget changes. Delta frames are never sampled.
type videoLevel uint8

const (
	fullHDPort videoLevel = iota
	mediumHDPort
	lowHDPort
)

var hdLevels = [...]struct{ size, w, h, bitrate, peak string }{
	{"1280:720", "1280", "720", "1600k", "1850k"},
	{"960:540", "960", "540", "850k", "1000k"},
	{"640:360", "640", "360", "400k", "500k"},
}

type videoBudget struct {
	missingTail atomic.Uint64
	// Accessed under mediaPriority.mu. A single gateway coordinates ramps,
	// including cameras being admitted during an overload.
	floor                          videoLevel
	since, relax, nextDown, nextUp time.Time
	reductions, restores, alarms   uint64
	frames                         [3]atomic.Uint64
}

type streamBudget struct {
	capable                atomic.Bool
	current                videoLevel
	pressureUntil, changed time.Time // protected by mediaPriority.mu
}

// Worker delay affects only this stream. A slow camera cannot cause a
// global reduction unless local audio dispatch is also late.
func (v *videoEncoder) congested(now time.Time) {
	if v.priority == nil || !v.quality.capable.Load() {
		return
	}
	p := v.priority
	p.mu.Lock()
	v.quality.pressureUntil = now.Add(8 * time.Second)
	p.mu.Unlock()
}

func (v *videoEncoder) keyBudget(now time.Time) videoLevel {
	p := v.priority
	if p == nil || !v.hd || !v.quality.capable.Load() {
		return fullHDPort
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	b, q := &p.budget, &v.quality
	if b.floor > 0 && !now.Before(b.relax) {
		b.floor--
		b.relax = now.Add(8 * time.Second)
	}
	target := b.floor
	if now.Before(q.pressureUntil) {
		target = max(target, mediumHDPort)
		if q.current == lowHDPort || q.current == mediumHDPort && q.pressureUntil.After(q.changed.Add(10*time.Second)) {
			target = lowHDPort
		}
	}
	// Only existing encoders need a staggered restart. A newly admitted
	// stream can immediately start at the current budget.
	switch {
	case target > q.current && (q.changed.IsZero() || !now.Before(b.nextDown)):
		q.current = target
		b.nextDown = now.Add(30 * time.Millisecond)
		b.reductions++
		q.changed = now
	case target < q.current && !now.Before(b.nextUp) && now.Sub(q.changed) >= 6*time.Second:
		q.current--
		b.nextUp = now.Add(350 * time.Millisecond)
		b.restores++
		q.changed = now
	}
	if q.changed.IsZero() {
		q.changed = now
	}
	return q.current
}

// Early warning for repeated one-packet delays. Do not suspend a camera
// for an early warning and never promote an already reduced stream.
func (p *mediaPriority) warn(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := &p.budget
	if len(p.jobs) > 0 && b.floor < lowHDPort {
		b.floor = mediumHDPort
		b.relax = now.Add(8 * time.Second)
	}
}

// With the priority lock held, give a lower resolution a chance before
// suspending jobs. Legacy workers retain the original protection path.
func (p *mediaPriority) lowerVideo(now time.Time) bool {
	b := &p.budget
	for _, job := range p.jobs {
		if job.encoder == nil || !job.encoder.quality.capable.Load() {
			continue
		}
		if b.floor != lowHDPort || !now.Before(b.relax) {
			b.since = now
		}
		b.floor = lowHDPort
		// A busy pool needs enough time to finish adapting all its jobs.
		b.relax = now.Add(10*time.Second + time.Duration(max(0, len(p.jobs)-10))*250*time.Millisecond)
		b.alarms++
		return now.Sub(b.since) < 4*time.Second
	}
	return false
}

// Only the negotiated v2 framing uses the two high length bits. No filter,
// dimension or codec strings can be supplied over the wire.
func decodeJobHeader(header [8]byte, adaptive bool) (uint32, videoLevel, error) {
	length := binary.BigEndian.Uint32(header[:4])
	level := videoLevel(length >> 30)
	length &= 0x3fffffff
	if length > maxVideoBytes || level > lowHDPort || level != 0 && (!adaptive || length == 0) {
		return 0, 0, errWire
	}
	return length, level, nil
}
