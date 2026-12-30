// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/binary"
	"log"
	"strings"
	"time"
)

// A run owns the room slot, subscriptions, meeting clock and transcript.
// Only this connection and its recognizer are replaced on a transport error.
type captionConnection struct {
	prefix    captionPrefix
	room      *captionRoom
	run       *captionRun
	worker    *captionWorker
	release   func()
	stop      func() bool
	deadline  *time.Timer
	retries   int
	connected time.Time
	lastAudio time.Time
	coldUntil time.Time
}

const captionRetryLimit = 3

func (c *captionConnection) close() {
	if c.worker == nil {
		return
	}
	c.deadline.Stop()
	c.stop()
	c.release()
	c.worker = nil
}

func (c *captionConnection) notify(ready bool) bool {
	h, r := c.room, c.run
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running.Load() != r || r.ctx.Err() != nil {
		return false
	}
	r.ready = ready
	for _, s := range h.listeners {
		if s.lang != "" {
			h.status(s, h.state(s))
		}
	}
	return true
}

func (c *captionConnection) connect(reason string) bool {
	c.close()
	ctx := c.run.ctx
	if reason != "" && !c.notify(false) {
		return false
	}
	for ctx.Err() == nil {
		if reason != "" {
			if c.retries >= captionRetryLimit {
				log.Printf("captions: recovery exhausted (%s)", reason)
				return false
			}
			delay := captionNodeBackoff << c.retries
			c.retries++
			log.Printf("captions: %s, retry %d in %s", reason, c.retries, delay)
			select {
			case <-ctx.Done():
				return false
			case <-time.After(delay):
			}
		}
		w, release := c.room.pool.acquire(ctx)
		if w == nil {
			reason = "unavailable"
			continue
		}
		c.worker, c.release = w, release
		c.stop = context.AfterFunc(ctx, w.cancel)
		c.deadline = time.AfterFunc(6*time.Second, w.cancel)
		c.deadline.Stop()
		c.connected = time.Now()
		c.coldUntil = c.connected.Add(2 * time.Second)
		c.lastAudio = time.Time{}
		if !c.notify(true) {
			return false
		}
		if reason != "" {
			log.Printf("captions: reconnected after %d attempts", c.retries)
		}
		return true
	}
	return false
}

// A room can start with minutes of silence. Allow extra time for the first
// real inference, even if the readiness handshake was instantaneous.
func (c *captionConnection) timeout(now time.Time, audio bool) time.Duration {
	if audio {
		if now.Sub(c.lastAudio) >= time.Minute {
			c.coldUntil = now.Add(2 * time.Second)
		}
		c.lastAudio = now
	}
	if now.Before(c.coldUntil) {
		return 12 * time.Second
	}
	return 6 * time.Second
}

func (c *captionConnection) exchange(pcm []byte) ([]byte, string) {
	w := c.worker
	sent := time.Now()
	c.deadline.Reset(c.timeout(sent, pcm[1] != 0))
	n, err := w.stdin.Write(pcm)
	ok := err == nil && n == len(pcm) && w.scan.Scan()
	if !c.deadline.Stop() {
		return nil, "response timeout"
	}
	if !ok {
		return nil, "connection lost"
	}
	if w.observe != nil {
		w.observe(time.Since(sent))
	}
	// Do not renew the retry budget on a handshake followed by another EOF.
	if sent.Sub(c.connected) >= 30*time.Second {
		c.retries = 0
	}
	return w.scan.Bytes(), ""
}

// Keep up to eight seconds of uncommitted audio. Each 100 ms tick can
// include up to 40 distinct tracks during rapid microphone changes. Cap
// the aggregate separately at eight continuous microphones (~6 MiB).
const (
	replayTicks  = 80
	replayBlocks = 8 * replayTicks
)

type captionPhrase struct {
	first, last uint32
	clipped     bool
}

type captionPrefix struct {
	packets [][]byte
	tracks  map[string]captionPhrase
	blocks  int
}

func (p *captionPrefix) accept(pcm []byte, replies []captionResult, source string) {
	ms := binary.LittleEndian.Uint32(pcm[2:])
	if pcm[1] > 0 && p.tracks == nil {
		p.tracks = make(map[string]captionPhrase)
	}
	// capture has already excluded Opus comfort noise. An open microphone
	// sending only silence must not extend another track's active phrase.
	for off := 6; off < len(pcm); off += captionTrackStride {
		id := strings.TrimRight(string(pcm[off:off+36]), "\x00")
		t, ok := p.tracks[id]
		if !ok {
			t.first = ms
		}
		t.last = ms
		p.tracks[id] = t
	}
	for _, r := range replies {
		if r.GapMS > 0 {
			*p = captionPrefix{}
			return
		}
		// The source final is synchronous. Translations of that phrase
		// may arrive when a new one has already started on the same mic.
		if r.Final && r.Lines[source] != "" {
			delete(p.tracks, r.Speaker)
		}
	}
	if len(p.tracks) == 0 {
		*p = captionPrefix{}
		return
	}
	p.packets = append(p.packets, pcm)
	p.blocks += cap(pcm) / captionTrackStride
	// Eviction invalidates only phrases which actually began before
	// the retained window. Do not replay a truncated tail as a new phrase.
	start := 0
	for len(p.packets)-start > replayTicks || p.blocks > replayBlocks {
		p.blocks -= cap(p.packets[start]) / captionTrackStride
		start++
	}
	kept := binary.LittleEndian.Uint32(p.packets[start][2:])
	oldest := ms
	usable := false
	for id, t := range p.tracks {
		if ms-t.last >= 2000 {
			delete(p.tracks, id)
			continue
		}
		if t.clipped {
			continue
		}
		if t.first < kept || ms-t.first >= replayTicks*100 {
			t.clipped = true
			p.tracks[id] = t
			continue
		}
		oldest = min(oldest, t.first)
		usable = true
	}
	if !usable {
		p.packets = nil
		p.blocks = 0
		return
	}
	for binary.LittleEndian.Uint32(p.packets[start][2:]) < oldest {
		p.blocks -= cap(p.packets[start]) / captionTrackStride
		start++
	}
	clear(p.packets[:start])
	p.packets = p.packets[start:]
}

// Each packet belongs exclusively to this connection. Filter it in place
// on recovery, retaining the original clock and silence ticks. A speaker
// may have finished several turns while a different one was still talking.
func (p *captionPrefix) replay() ([][]byte, bool) {
	gap := false
	for _, t := range p.tracks {
		gap = gap || t.clipped
	}
	for i, pcm := range p.packets {
		ms := binary.LittleEndian.Uint32(pcm[2:])
		out := pcm[:6]
		out[1] = 0
		for off := 6; off < len(pcm); off += captionTrackStride {
			id := strings.TrimRight(string(pcm[off:off+36]), "\x00")
			if t, ok := p.tracks[id]; ok && !t.clipped && ms >= t.first {
				out = append(out, pcm[off:off+captionTrackStride]...)
				out[1]++
			}
		}
		p.packets[i] = out
	}
	packets := p.packets
	*p = captionPrefix{}
	return packets, gap
}

// The unacknowledged packet follows any replayed prefix. Process replies
// in order so a second disconnection cannot duplicate a committed line.
func (c *captionConnection) send(pcm []byte, delivery *captionDelivery, accept func([]byte, []byte) bool) bool {
	r := c.run
	todo := [][]byte{pcm}
	for len(todo) > 0 && r.ctx.Err() == nil {
		current := todo[0]
		data, reason := c.exchange(current)
		if reason != "" {
			if !c.connect(reason) {
				return false
			}
			packets, gap := c.prefix.replay()
			if gap {
				stamp := int64(binary.LittleEndian.Uint32(current[2:]))
				if !delivery.put(captionResult{Millis: stamp, interrupted: true, Final: true}) {
					return false
				}
			}
			todo = append(packets, todo...)
			continue
		}
		if !accept(current, data) {
			return false
		}
		todo = todo[1:]
	}
	return r.ctx.Err() == nil
}
