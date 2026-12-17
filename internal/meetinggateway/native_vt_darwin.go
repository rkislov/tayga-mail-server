// SPDX-License-Identifier: Apache-2.0
//go:build darwin && cgo

package meetinggateway

/*
#cgo LDFLAGS: -framework VideoToolbox -framework CoreMedia -framework CoreVideo -framework CoreFoundation
#include "native_vt.h"
*/
import "C"

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"unsafe"

	"github.com/pion/rtp"
)

const nativeVTAvailable = true

type vtStream struct {
	handle       *C.tg_vt
	hevc         bool
	sets         [3][]byte
	data, output []byte
}

func vtBytes(b []byte) *C.uint8_t {
	return (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(b)))
}

func newVTStream(input string) (*vtStream, error) {
	var hevc C.int
	if input == hevcCodec {
		hevc = 1
	}
	s := &vtStream{handle: C.tg_vt_new(hevc), hevc: hevc != 0}
	if s.handle == nil {
		return nil, errors.New("cannot allocate VideoToolbox session")
	}
	return s, nil
}

func (s *vtStream) close() { C.tg_vt_free(s.handle) }

// Parameter sets are copied only on change. CoreMedia consumes AVCC/HVCC
// instead of the Annex B representation that the worker protocol carries.
func (s *vtStream) prepare(b []byte) error {
	s.data = s.data[:0]
	changed := false
	for len(b) > 0 {
		var n []byte
		n, b = nextNAL(b)
		if len(n) < 2 || n[0]&128 != 0 {
			return errWire
		}
		kind := int(n[0] & 31)
		slot := kind - 6
		if s.hevc {
			kind = int(n[0] >> 1 & 63)
			slot = kind - 32
			if kind > 34 {
				continue
			}
		} else {
			if kind != 7 && kind != 8 {
				if kind == 0 || kind > 5 {
					continue
				}
				slot = -1
			}
		}
		if slot >= 0 && slot < 3 {
			if len(n) > 65536 {
				return errWire
			}
			if !bytes.Equal(s.sets[slot], n) {
				s.sets[slot] = append(s.sets[slot][:0], n...)
				changed = true
			}
			continue
		}
		if len(n)+4+len(s.data) > maxVideoBytes {
			return errWire
		}
		s.data = binary.BigEndian.AppendUint32(s.data, uint32(len(n)))
		s.data = append(s.data, n...)
	}
	vps, sps, pps := s.sets[0], s.sets[1], s.sets[2]
	if len(s.data) == 0 || len(sps) == 0 || len(pps) == 0 || s.hevc && len(vps) == 0 {
		return errWire
	}
	if changed {
		status := C.tg_vt_format(s.handle, vtBytes(vps), C.int(len(vps)), vtBytes(sps), C.int(len(sps)), vtBytes(pps), C.int(len(pps)))
		if status != 0 {
			return fmt.Errorf("VideoToolbox input format: %d", status)
		}
	}
	return nil
}

type vtLevel struct{ width, height, rate, peak C.int }

var vtLevels = func() (out [len(hdLevels)]vtLevel) {
	for i, level := range hdLevels {
		w, _ := strconv.Atoi(level.w)
		h, _ := strconv.Atoi(level.h)
		r, _ := strconv.Atoi(strings.TrimSuffix(level.bitrate, "k"))
		p, _ := strconv.Atoi(strings.TrimSuffix(level.peak, "k"))
		out[i] = vtLevel{C.int(w), C.int(h), C.int(r * 1000), C.int(p * 1000)}
	}
	return
}()

func (s *vtStream) picture(u accessUnit) ([]byte, error) {
	if u.level > lowHDPort {
		return nil, errWire
	}
	if err := s.prepare(u.payload); err != nil {
		return nil, err
	}
	profile := vtLevels[u.level]
	n := int(C.tg_vt_picture(s.handle, vtBytes(s.data), C.int(len(s.data)), profile.width, profile.height, profile.rate, profile.peak))
	if n <= 0 || n > maxVideoBytes {
		return nil, fmt.Errorf("VideoToolbox picture: %d", n)
	}
	need := min(maxVideoBytes, n+4096)
	if cap(s.output) < need {
		s.output = make([]byte, min(maxVideoBytes, 2*need))
	}
	size := int(C.tg_vt_output(s.handle, vtBytes(s.output), C.int(cap(s.output))))
	if size <= 0 || size > cap(s.output) {
		return nil, fmt.Errorf("VideoToolbox output: %d", size)
	}
	return s.output[:size], nil
}

func (v *videoEncoder) nativeVideo(ctx context.Context, u accessUnit, deliver func(*rtp.Packet) error) error {
	stream, err := newVTStream(v.input)
	if err != nil {
		return err
	}
	defer stream.close()
	var seq uint16
	ssrc := rand.Uint32() | 1
	send := func(p *rtp.Packet) error { p.PayloadType = 96; p.SSRC = ssrc; return deliver(p) }
	for ctx.Err() == nil {
		frame, err := stream.picture(u)
		if err != nil {
			return err
		}
		u.payload = frame
		if err := sendNative(v.output, u, &seq, send); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case u = <-v.queue:
		}
	}
	return ctx.Err()
}
