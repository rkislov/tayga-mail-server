// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"

	"github.com/pion/rtp"
)

// All changes are serialized by camera.mu. The notification is coalesced:
// the runner always looks up the current encoder, never a queued old one.
func (c *cameraOutput) setEncoder(v *videoEncoder) {
	if c.encoder == v {
		return
	}
	c.encoder = v
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

func (c *cameraOutput) useEncoder(stream *rtpStream, input string) {
	// Screens and VP8-only connections always use their original worker.
	if c.changed == nil {
		return
	}
	base := stream.outgoing
	if base == nil || input == stream.codec {
		c.setEncoder(nil)
		return
	}
	if c.encoder != nil && c.encoder.input == input {
		return
	}
	v := newVideoEncoder(base.executable, input, base.output, base.profile, nil)
	v.hd, v.pool, v.priority = base.hd, base.pool, base.priority
	c.setEncoder(v)
}

// The same participant can switch speakers or move from native video
// to VP8 for recording. Release the old worker before acquiring another.
// Waiting here never blocks the RTP reader or the camera mutex.
func (m *meeting) runCameraOutput(ctx context.Context, stream *rtpStream) error {
	c := &m.video
	var running *videoEncoder
	var cancel context.CancelFunc
	var finished chan error
	stop := func() {
		if running != nil {
			cancel()
			<-finished
			finished, running = nil, nil
		}
	}
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-finished:
			cancel()
			c.mu.Lock()
			current := c.encoder == running
			c.mu.Unlock()
			finished, running = nil, nil
			if current {
				return err
			}
		case <-c.changed:
			c.mu.Lock()
			next := c.encoder
			c.mu.Unlock()
			if running == next {
				continue
			}
			stop()
			if next == nil {
				continue
			}
			child, closeChild := context.WithCancel(ctx)
			cancel = closeChild
			running = next
			finished = make(chan error, 1)
			go func(done chan<- error) {
				done <- next.run(child, func(p *rtp.Packet) error {
					c.mu.Lock()
					defer c.mu.Unlock()
					// Never splice buffered output from an earlier source.
					if c.encoder != next || c.source == nil || int32(p.Timestamp-c.first) < 0 {
						return nil
					}
					c.outputSeq++
					p.SequenceNumber, p.SSRC = c.outputSeq, c.ssrc
					if p.Marker && next.input != vp8Codec {
						m.server.translatedCameras.Add(1)
					}
					return m.sendVideo(stream, p)
				})
			}(finished)
		}
	}
}
