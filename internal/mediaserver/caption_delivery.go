// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"sync"
)

// The microphone FIFO is authoritative for transcription. A temporary stall
// must not silently splice words together. Bound both time and track memory
// (about 4 MiB PCM per room), and surface a hard overrun to subscribers.
const transcriptFrames = 30 * 50
const transcriptTracks = 2048

func (r *captionRun) enqueue(f captionFrame) {
	n := int32(len(f.tracks))
	if r.queued.Add(n) <= transcriptTracks {
		select {
		case r.frames <- f:
			return
		default:
		}
	}
	r.queued.Add(-n)
	r.cancel()
}

// Never stall the ASR reader on rendering. A final supersedes drafts for
// that microphone and language, never another final. Coalescing across
// languages would lose translations that finish on different ticks.
type draftKey struct{ speaker, lang string }
type captionDelivery struct {
	mu     sync.Mutex
	finals []captionResult
	drafts map[draftKey]captionResult
	wake   chan struct{}
}

func newCaptionDelivery() *captionDelivery {
	return &captionDelivery{drafts: make(map[draftKey]captionResult), wake: make(chan struct{}, 1)}
}

func (q *captionDelivery) put(line captionResult) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	line.Vector = nil
	if line.GapMS > 0 || line.interrupted {
		clear(q.drafts)
	}
	if line.Final {
		if len(q.finals) >= 256 {
			return false
		}
		q.finals = append(q.finals, line)
	}
	for lang, text := range line.Lines {
		key := draftKey{line.Speaker, lang}
		if line.Final {
			if old, ok := q.drafts[key]; ok && old.Millis <= line.Millis {
				delete(q.drafts, key)
			}
			continue
		}
		if len(q.drafts) < 256 || q.drafts[key].Speaker != "" {
			part := line
			part.Lines = map[string]string{lang: text}
			q.drafts[key] = part
		}
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

func (q *captionDelivery) take() (captionResult, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.finals) > 0 {
		v := q.finals[0]
		q.finals[0] = captionResult{}
		q.finals = q.finals[1:]
		return v, true
	}
	for key, v := range q.drafts {
		delete(q.drafts, key)
		return v, true
	}
	return captionResult{}, false
}

func (q *captionDelivery) deliver(ctx context.Context, send func(captionResult)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		}
		for ctx.Err() == nil {
			next, ok := q.take()
			if !ok {
				break
			}
			send(next)
		}
	}
}
