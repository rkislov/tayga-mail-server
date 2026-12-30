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

// Keep only a short, uncommitted single-microphone phrase in RAM. The packet
// builder allocates fresh data for each tick. Never replay a final, splice
// concurrent microphones, or let a long utterance grow the buffer indefinitely.
type captionPrefix struct {
	packets [][]byte
	speaker string
	last    uint32
	multi   bool
	gap     bool
}

func (p *captionPrefix) accept(pcm []byte, replies []captionResult, source string) {
	ms := binary.LittleEndian.Uint32(pcm[2:])
	if pcm[1] > 0 {
		id := strings.TrimRight(string(pcm[6:42]), "\x00")
		if pcm[1] > 1 || (p.speaker != "" && id != p.speaker) {
			p.multi = true
			p.gap = true
		}
		p.speaker, p.last = id, ms
	}
	// Translations can arrive after the next utterance has begun.
	for _, r := range replies {
		if r.GapMS > 0 || (r.Final && r.Speaker == p.speaker && r.Lines[source] != "" && !p.multi) {
			*p = captionPrefix{}
			return
		}
	}
	if ms-p.last >= 2000 && pcm[1] == 0 {
		*p = captionPrefix{}
	}
	if p.speaker == "" {
		return
	}
	if p.gap || len(p.packets) >= 80 {
		p.gap = true
		p.packets = nil
		return
	}
	p.packets = append(p.packets, pcm)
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
			if c.prefix.gap {
				stamp := int64(binary.LittleEndian.Uint32(current[2:]))
				if !delivery.put(captionResult{Millis: stamp, interrupted: true, Final: true}) {
					return false
				}
			}
			todo = append(c.prefix.packets, todo...)
			c.prefix = captionPrefix{}
			continue
		}
		if !accept(current, data) {
			return false
		}
		todo = todo[1:]
	}
	return r.ctx.Err() == nil
}
