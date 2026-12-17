// SPDX-License-Identifier: Apache-2.0
//go:build darwin && cgo

package meetinggateway

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/pion/rtp"
)

func TestNativeVTRejectsInvalidInput(t *testing.T) {
	for _, codec := range []string{avcCodec, hevcCodec} {
		s, err := newVTStream(codec)
		check(t, err)
		defer s.close()
		for _, raw := range [][]byte{nil, {0, 0, 1}, {0, 0, 1, 0x65, 1}, {0, 0, 0, 1, 0x80, 1}, {0, 0, 1, 0x67, 1}} {
			if s.prepare(raw) == nil {
				t.Fatal("accepted incomplete access unit")
			}
		}
		if _, err := s.picture(accessUnit{level: 3}); err == nil {
			t.Fatal("accepted invalid level")
		}
	}
}

func TestNativeVTTransitions(t *testing.T) {
	exe := os.Getenv("TAYGA_TEST_FFMPEG")
	if os.Getenv("TAYGA_TEST_ACCELERATOR") != "videotoolbox" || exe == "" {
		t.Skip("requires Apple hardware and FFmpeg")
	}
	for _, job := range conversions[5:] {
		t.Run(job.input+"-"+job.output, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			v := newVideoEncoder("/missing", job.input, job.output, job.profile, nil)
			v.hd, v.nativeVT = true, true
			payload := videoFrame(t, exe, job.input, "blue")
			levels := []videoLevel{fullHDPort, lowHDPort, mediumHDPort, fullHDPort}
			for i, level := range levels {
				v.enqueue(accessUnit{level: level, timestamp: 0xfffff000 + uint32(i)*3000, payload: payload})
			}
			recv := newVideoEncoder("", job.output, "", "", nil)
			done := errors.New("done")
			var seq uint16
			var got int
			err := v.run(ctx, func(p *rtp.Packet) error {
				if p.SequenceNumber != seq+1 || p.PayloadType != 96 || p.Timestamp != 0xfffff000+uint32(got)*3000 || len(p.Payload) > 1160 {
					t.Fatal("unexpected RTP framing")
				}
				seq = p.SequenceNumber
				recv.push(p)
				if !p.Marker {
					return nil
				}
				select {
				case frame := <-recv.queue:
					if !recv.isKey(frame) {
						t.Fatal("missing random access picture")
					}
					format := "hevc"
					if job.output == avcCodec {
						format = "h264"
					}
					cmd := exec.CommandContext(ctx, exe, "-v", "error", "-f", format, "-i", "pipe:0", "-frames:v", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
					cmd.Stdin = bytes.NewReader(frame.payload)
					raw, err := cmd.Output()
					check(t, err)
					target := vtLevels[levels[got]]
					if len(raw) != int(target.width*target.height)*3/2 {
						t.Fatal("wrong dimensions", got, len(raw))
					}
				default:
					t.Fatal("incomplete frame")
				}
				got++
				if got == len(levels) {
					return done
				}
				return nil
			})
			if !errors.Is(err, done) {
				t.Fatal(err)
			}
		})
	}
}
