// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"slices"
	"testing"
	"time"

	codec "github.com/pion/opus"
)

// The sustained load test sends the same three 20 ms frames in one 60 ms
// RTP packet. RFC 6716 section 3.2.5, code 3, variable-length frames, no
// padding. The frames come directly from the mono fixture encoder.
func groupOpus(dst []byte, frames [][]byte) []byte {
	if len(frames) != 3 || len(frames[0]) == 0 || frames[0][0]&3 != 0 {
		return nil
	}
	toc := frames[0][0]
	dst = append(dst, toc|3, 0x83)
	for i, frame := range frames {
		if len(frame) < 1 || frame[0] != toc || len(frame) > 1276 {
			return nil
		}
		if i == 2 {
			break
		}
		size := len(frame) - 1
		if size < 252 {
			dst = append(dst, byte(size))
		} else {
			low := 252 + size%4
			dst = append(dst, byte(low), byte((size-low)/4))
		}
	}
	for _, frame := range frames {
		dst = append(dst, frame[1:]...)
	}
	return dst
}

// Never turn a 15 minute stream into a slower replay. If an entire slot
// was missed at the source, retain its place in the RTP timeline and WER
// reference. Account for it separately from ASR gaps and fail the run.
func duePacket(seq, total int, elapsed time.Duration) int {
	tick := int(elapsed/(60*time.Millisecond)) * 3
	return min(total, max(seq, tick))
}

func TestCaptionLiveClock(t *testing.T) {
	if duePacket(3, 1500, 119*time.Millisecond) != 3 || duePacket(3, 1500, 120*time.Millisecond) != 6 ||
		duePacket(0, 1500, 45*time.Second) != 1500 || duePacket(6, 1500, 0) != 6 {
		t.Fatal("incorrect real-time slot")
	}
}

func TestCaptionOpusGrouping(t *testing.T) {
	enc, err := codec.NewEncoder(codec.WithSampleRate(48000), codec.WithChannels(1), codec.WithBitrate(32000), codec.WithApplication(codec.ApplicationVoIP))
	if err != nil {
		t.Fatal(err)
	}
	one, err := codec.NewDecoderWithOutput(48000, 1)
	if err != nil {
		t.Fatal(err)
	}
	many, err := codec.NewDecoderWithOutput(48000, 1)
	if err != nil {
		t.Fatal(err)
	}
	var frames [][]byte
	var raw [2 * voiceSamples]byte
	for i := range 18 {
		for j := range raw {
			raw[j] = byte(j*j + 3*i + j*i)
		}
		var payload [1275]byte
		n, e := enc.Encode(raw[:], payload[:])
		if e != nil {
			t.Fatal(e)
		}
		frames = append(frames, slices.Clone(payload[:n]))
		if len(frames) != 3 {
			continue
		}
		var want, got [3 * voiceSamples]int16
		for offset, f := range frames {
			n, e := one.DecodeToInt16(f, want[offset*voiceSamples:])
			if e != nil || n != voiceSamples {
				t.Fatal(n, e)
			}
		}
		n, e = many.DecodeToInt16(groupOpus(nil, frames), got[:])
		if e != nil || n != len(want) || got != want {
			t.Fatal("grouping changed decoded audio", n, e)
		}
		frames = nil
	}
	if groupOpus(nil, [][]byte{{4, 1}, {5, 1}, {4, 1}}) != nil {
		t.Fatal("mixed configuration accepted")
	}
}
