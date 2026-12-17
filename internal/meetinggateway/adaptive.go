// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"errors"
	"time"
)

// The gateway clocks both ends of a job. No clock synchronization or
// protocol extension is needed. SD can intentionally omit frames, so only
// the HD path with exact per-picture acknowledgments contributes samples.
type pendingFrame struct {
	level videoLevel
	stamp uint32
	sent  time.Time
}

type streamFeedback struct {
	encoder             *videoEncoder
	pool                *videoPool
	node, target        *videoNode
	since               time.Time
	frames, depth, slow int
	total               time.Duration
}

type nodePerformance struct {
	updated, nextProbe, nextResume time.Time
	delay                          time.Duration
	fps, backlog                   float64
	reports, reductions, moves     uint64
	limit                          int
}

var errRebalance = errors.New("video stream reassigned")

// A sparse or muted camera isn't a slow worker. Only downgrade when a
// backlog accompanies slow delivery. Samples are per stream, not per RTP
// fragment, so a large IDR or a single busy connection cannot dominate.
func (s *streamFeedback) ack(frame pendingFrame, depth int, now time.Time, output string) {
	if s.since.IsZero() {
		s.since = now
		return // exclude initial codec setup
	}
	s.frames++
	s.total += now.Sub(frame.sent)
	s.depth += depth
	elapsed := now.Sub(s.since)
	if elapsed < time.Second {
		return
	}
	delay := s.total / time.Duration(s.frames)
	backlog := float64(s.depth) / float64(s.frames)
	fps := float64(s.frames) / elapsed.Seconds()
	s.since, s.frames, s.total, s.depth = now, 0, 0, 0
	// Hardware/codec buffering can add a stable delay at full rate.
	// Use that delay for placement, but require a throughput deficit
	// or a delay beyond the 16-picture budget before disrupting a call.
	slow := backlog >= 5 && (delay >= 600*time.Millisecond ||
		(fps < 27 && delay >= 350*time.Millisecond) || (fps < 24 && delay >= 250*time.Millisecond))
	if slow {
		s.slow++
	} else {
		s.slow = 0
	}
	if s.encoder != nil && (slow || backlog >= 4 && delay >= 150*time.Millisecond && fps < 28) {
		s.encoder.congested(now)
	}
	p := s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	n := s.node
	m := &n.performance
	if m.updated.IsZero() || now.Sub(m.updated) > 10*time.Second {
		m.delay, m.fps, m.backlog = delay, fps, backlog
	} else {
		m.delay += (delay - m.delay) / 4
		m.fps += (fps - m.fps) / 4
		m.backlog += (backlog - m.backlog) / 4
	}
	m.updated = now
	m.reports++
	if s.slow < 2 {
		return
	}

	// Reduce admission once per node per interval, never once per
	// concurrent session. Existing video continues if there is no spare.
	if !now.Before(m.nextProbe) || m.limit == 0 {
		current := m.limit
		if current == 0 {
			current = n.Streams
		}
		m.limit = max(1, min(current, n.active)-max(1, n.active/5))
		m.reductions++
	}
	// Repeated slow windows must not unlock an extra probe at expiry.
	m.nextProbe = now.Add(4 * time.Second)
	// A single stream may leave a congested node at a time. Reserve the
	// destination under the same lock as admission. The current frame
	// must be delivered completely before the worker connection changes.
	if now.Sub(p.lastMove) < 3*time.Second {
		return
	}
	alt := p.choose(output, map[*videoNode]bool{n: true}, now, moveStream)
	if alt != nil {
		p.lastMove = now
		m.moves++
		s.target = alt
	}
}

// Called with videoPool.mu held. After a quiet interval probe capacity one
// slot at a time, even when every old stream has already left the node.
func (n *videoNode) capacity(now time.Time) int {
	m := &n.performance
	if m.limit == 0 {
		return n.Streams
	}
	if !now.Before(m.nextProbe) {
		steps := 1 + int(now.Sub(m.nextProbe)/(2*time.Second))
		m.limit = min(n.Streams, m.limit+steps)
		m.nextProbe = m.nextProbe.Add(time.Duration(steps) * 2 * time.Second)
		if m.limit == n.Streams {
			m.limit = 0
			return n.Streams
		}
	}
	return m.limit
}

// A busy node has less usable capacity even before the hard limit is
// reached. Ignore stale samples and bias away from queues, not low FPS alone.
func (n *videoNode) pressure(now time.Time) float64 {
	m := &n.performance
	if m.updated.IsZero() || now.Sub(m.updated) > 8*time.Second || m.backlog < 3 {
		return 0
	}
	return min(4.0, max(0.0, float64(m.delay-180*time.Millisecond)/float64(220*time.Millisecond)))
}

type admissionMode uint8

const (
	newStream admissionMode = iota
	moveStream
	resumeStream
)

// choose reserves an eligible slot. Caller holds the pool mutex.
func (p *videoPool) choose(output string, tried map[*videoNode]bool, now time.Time, mode admissionMode) *videoNode {
	toTerminal := output != vp8Codec
	var best *videoNode
	var bestScore float64
	for _, n := range p.nodes {
		if tried[n] || !accepts(n.Direction, toTerminal) || n.retry.After(now) {
			continue
		}
		limit := n.capacity(now)
		if n.active >= n.Streams {
			continue
		}
		if mode == resumeStream {
			// A paused camera already had a slot. After the audio quiet
			// period, allow a paced retry even when new admissions are
			// throttled. Never exceed the configured concurrency.
			if now.Before(n.performance.nextResume) {
				continue
			}
			limit = n.Streams
		} else if n.active >= limit {
			continue
		}
		cost := n.pressure(now)
		if mode == moveStream && (cost >= .75 || limit < n.Streams) {
			continue
		}
		// Respect the operator's codec preference until measured delay
		// outweighs it. Hard stream and direction limits are never relaxed.
		score := float64(n.active)/float64(limit) + cost
		if toTerminal && n.PreferredOutput != "" {
			if output == avcCodec && n.PreferredOutput == "h264" || output == hevcCodec && n.PreferredOutput == "h265" {
				score -= 1
			} else {
				score += 1
			}
		}
		if best == nil || score < bestScore {
			best, bestScore = n, score
		}
	}
	if best != nil {
		if mode == resumeStream {
			best.performance.nextResume = now.Add(2 * time.Second)
		}
		best.active++
		best.starts++
	}
	return best
}
