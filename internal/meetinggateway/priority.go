// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/pion/rtp"
)

// This budget belongs to one gateway. Only live conversions hold leases.
// Native forwarding, audio codecs, DTMF and signaling never wait for one.
type videoLease struct {
	encoder *videoEncoder
	cancel  context.CancelFunc
}

type mediaPriority struct {
	budget                         videoBudget
	mu                             sync.Mutex
	jobs                           []*videoLease
	nextCut, quietUntil, rampUntil time.Time
	cuts, suspended, retries       uint64
}

func (p *mediaPriority) acquire(parent context.Context) (context.Context, *videoLease) {
	return p.admitVideo(parent, nil)
}

func (p *mediaPriority) admitVideo(parent context.Context, v *videoEncoder) (context.Context, *videoLease) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if parent.Err() != nil {
		return nil, nil
	}
	if now.Before(p.quietUntil) {
		// New callers may have arrived while old cameras were suspended.
		// Continue pacing until two seconds without a denied request.
		if end := p.quietUntil.Add(2 * time.Second); end.After(p.rampUntil) {
			p.rampUntil = end
		}
		return nil, nil
	}
	if now.Before(p.rampUntil) {
		p.quietUntil = now.Add(500 * time.Millisecond)
	}
	ctx, cancel := context.WithCancel(parent)
	job := &videoLease{encoder: v, cancel: cancel}
	p.jobs = append(p.jobs, job)
	return ctx, job
}

func (p *mediaPriority) release(job *videoLease) {
	job.cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, j := range p.jobs {
		if j == job {
			copy(p.jobs[i:], p.jobs[i+1:])
			p.jobs[len(p.jobs)-1] = nil
			p.jobs = p.jobs[:len(p.jobs)-1]
			return
		}
	}
}

func (p *mediaPriority) protect(now time.Time) {
	p.mu.Lock()
	if now.Before(p.nextCut) {
		p.mu.Unlock()
		return
	}
	p.nextCut = now.Add(time.Second)
	if p.lowerVideo(now) {
		p.mu.Unlock()
		return
	}
	p.quietUntil = now.Add(3 * time.Second)
	p.cuts++
	// Back off the most recent jobs first. Cancel outside the lock;
	// concurrent blocked writes are interrupted by the encoder context.
	count := (len(p.jobs) + 4) / 5
	pos := len(p.jobs) - count
	stop := append([]*videoLease(nil), p.jobs[pos:]...)
	clear(p.jobs[pos:])
	p.jobs = p.jobs[:pos]
	p.rampUntil = p.quietUntil.Add(time.Duration(max(6, count)) * 500 * time.Millisecond)
	p.suspended += uint64(count)
	p.mu.Unlock()
	for _, job := range stop {
		job.cancel()
	}
	if count > 0 {
		log.Printf("late audio dispatch, suspending %d video conversions", count)
	}
}

type voiceWatch struct{ last, late, warning time.Time }

// Use actual wake times, not just tick timestamps: one scheduler stall
// may deliver both a late tick and a coalesced tick in quick succession.
func (w *voiceWatch) observe(p *mediaPriority, due, now time.Time, period time.Duration) {
	lag := now.Sub(due)
	if !w.last.IsZero() {
		lag = now.Sub(w.last) - period
	}
	w.last = now
	if lag >= 20*time.Millisecond && lag < 35*time.Millisecond {
		if !w.warning.IsZero() && now.Sub(w.warning) <= time.Second {
			p.warn(now)
			w.warning = time.Time{}
		} else {
			w.warning = now
		}
	}
	if lag < 35*time.Millisecond {
		return
	}
	if lag >= 100*time.Millisecond || (!w.late.IsZero() && now.Sub(w.late) <= time.Second) {
		w.late = time.Time{}
		p.protect(now)
	} else {
		w.late = now
	}
}

// A refused or lost video job must not end the audio dialog. Drain
// stale pictures while suspended, then resume only on a fresh keyframe.
// A worker process has no priority controller: its errors still propagate
// to the calling gateway for failover.
func (v *videoEncoder) runFrom(parent context.Context, first accessUnit, deliver func(*rtp.Packet) error) error {
	p := v.priority
	if p == nil {
		return v.attempt(parent, first, deliver, false)
	}
	var started bool
	var seq uint16
	var ssrc uint32
	send := func(pkt *rtp.Packet) error {
		if !started {
			seq, ssrc = pkt.SequenceNumber, pkt.SSRC
			started = true
		}
		pkt.SequenceNumber, pkt.SSRC = seq, ssrc
		seq++
		return deliver(pkt)
	}
	backoff := 500 * time.Millisecond
	for parent.Err() == nil {
		delay := 500 * time.Millisecond
		if child, lease := p.admitVideo(parent, v); lease != nil {
			start := time.Now()
			err := v.attempt(child, first, send, started)
			canceled := child.Err() != nil
			p.release(lease)
			if parent.Err() != nil {
				return parent.Err()
			}
			if !canceled {
				p.mu.Lock()
				p.retries++
				p.mu.Unlock()
				if time.Since(start) > 10*time.Second {
					backoff = 500 * time.Millisecond
				}
				delay = backoff
				if backoff == 500*time.Millisecond {
					log.Printf("retrying video conversion %s to %s: %v", v.input, v.output, err)
				}
				backoff = min(4*time.Second, 2*backoff)
			}
		}
		wait, stop := context.WithTimeout(parent, delay)
		for wait.Err() == nil {
			select {
			case <-wait.Done():
			case <-v.queue:
			}
		}
		stop()
		var err error
		first, err = v.nextKey(parent)
		if err != nil {
			return err
		}
	}
	return parent.Err()
}
