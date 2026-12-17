// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"testing/iotest"
	"time"

	"github.com/pion/rtp"
)

func TestSoftwarePictureDelimiters(t *testing.T) {
	for _, hevc := range []bool{false, true} {
		aud := byte(9)
		if hevc {
			aud = 70
		}
		first := []byte{0, 0, 0, 1, aud, 1, 0, 0, 1, 5, 7, 0, 0, 3, 1, 9, 99}
		second := []byte{0, 0, 1, aud, 1, 0, 0, 1, 7, 6}
		scan := bufio.NewScanner(iotest.OneByteReader(bytes.NewReader(append(first, second...))))
		scan.Split(annexPictures(hevc))
		for _, raw := range [][]byte{first, second} {
			if !scan.Scan() || !bytes.Equal(scan.Bytes(), raw) {
				t.Fatal("incorrect AU framing", scan.Err())
			}
		}
		if scan.Scan() || scan.Err() != nil {
			t.Fatal("bad EOF")
		}
	}
}

func TestSoftwarePictureSwitch(t *testing.T) {
	exe := os.Getenv("TAYGA_TEST_FFMPEG")
	if exe == "" {
		t.Skip("requires FFmpeg")
	}
	for _, job := range conversions[5:] {
		t.Run(job.input, func(t *testing.T) {
			key := videoFrame(t, exe, job.input, "red")
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			v := newVideoEncoder(exe, job.input, job.output, job.profile, nil)
			v.hd = true
			levels := []videoLevel{fullHDPort, lowHDPort, mediumHDPort, fullHDPort}
			go func() {
				for i := 0; i < 32; i++ {
					select {
					case v.queue <- accessUnit{level: levels[i/8], timestamp: uint32(i * 3000), payload: key}:
					case <-ctx.Done():
						return
					}
				}
			}()
			var frame int
			done := errors.New("done")
			r := newVideoEncoder("", job.output, "", "", nil)
			err := v.run(ctx, func(p *rtp.Packet) error {
				if p.Timestamp != uint32(frame*3000) || p.PayloadType != 96 {
					t.Fatal("lost order", p.Timestamp, frame)
				}
				r.push(p)
				if p.Marker {
					select {
					case u := <-r.queue:
						if frame%8 == 0 && !r.isKey(u) {
							t.Fatal("missing key at resolution change")
						}
					default:
						t.Fatal("incomplete picture")
					}
					frame++
					if frame == 27 {
						return done
					}
				}
				return nil
			})
			if !errors.Is(err, done) {
				t.Fatal(err, frame)
			}
		})
	}
}

func TestSoftwarePictureTail(t *testing.T) {
	for _, test := range []struct {
		codec        string
		payload      []byte
		level        videoLevel
		stamp        uint32
		adaptive, ok bool
	}{
		{avcCodec, []byte{0x65, 7}, mediumHDPort, 9000, true, true},
		{avcCodec, []byte{0x7c, 0x45, 7}, lowHDPort, 9000, true, true},
		{hevcCodec, []byte{19 << 1, 1, 7}, lowHDPort, 9000, true, true},
		{hevcCodec, []byte{49 << 1, 1, 0x54, 7}, mediumHDPort, 9000, true, true},
		{avcCodec, []byte{0x65, 7}, mediumHDPort, 9000, false, false},
		{avcCodec, []byte{0x65, 7}, fullHDPort, 9000, true, false},
		{avcCodec, []byte{0x65, 7}, mediumHDPort, 12000, true, false},
		{avcCodec, []byte{0x41, 7}, mediumHDPort, 9000, true, false},
		{hevcCodec, []byte{49 << 1, 1, 0x14, 7}, mediumHDPort, 9000, true, false},
		{vp8Codec, []byte{0x65, 7}, mediumHDPort, 9000, true, false},
	} {
		v := newVideoEncoder("", avcCodec, test.codec, "", nil)
		v.quality.capable.Store(test.adaptive)
		v.priority = new(mediaPriority)
		pending := make(chan pendingFrame, 3)
		pending <- pendingFrame{stamp: 6000, level: fullHDPort}
		pending <- pendingFrame{stamp: 9000, level: test.level}
		pending <- pendingFrame{stamp: 12000, level: test.level}
		got, err := v.acknowledge(pending, &rtp.Packet{Header: rtp.Header{Marker: true, Timestamp: test.stamp}, Payload: test.payload})
		if (err == nil) != test.ok || test.ok && (got.stamp != 9000 || len(pending) != 1) || (v.priority.budget.missingTail.Load() == 1) != test.ok {
			t.Fatal(test, got, err)
		}
	}
}
