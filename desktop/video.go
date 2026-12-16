package main

import (
	"context"
	"image"
	"image/draw"
	"sync"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/samplebuilder"
	"github.com/thesyncim/govpx"
	xdraw "golang.org/x/image/draw"
)

type stream struct {
	slot   int
	screen bool
}
type still struct {
	img *image.RGBA
	at  time.Time
}
type frameBuffer struct {
	mu     sync.Mutex
	frames map[stream]still
}

func (f *frameBuffer) put(k stream, src *image.YCbCr) { f.store(context.Background(), k, src) }
func (f *frameBuffer) store(ctx context.Context, k stream, src *image.YCbCr) {
	f.storeSized(ctx, k, src, 0)
}

func (f *frameBuffer) storeSized(ctx context.Context, k stream, src *image.YCbCr, limit int) {
	b := src.Bounds()
	var dst *image.RGBA
	if size := max(b.Dx(), b.Dy()); limit > 0 && size > limit {
		dst = image.NewRGBA(image.Rect(0, 0, max(1, b.Dx()*limit/size), max(1, b.Dy()*limit/size)))
		xdraw.NearestNeighbor.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	} else {
		dst = image.NewRGBA(b)
		draw.Draw(dst, b, src, b.Min, draw.Src)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if f.frames == nil {
		f.frames = make(map[stream]still)
	}
	f.frames[k] = still{dst, time.Now()}
}
func (f *frameBuffer) forget(k stream) { f.mu.Lock(); defer f.mu.Unlock(); delete(f.frames, k) }
func (f *frameBuffer) get(k stream) *image.RGBA {
	f.mu.Lock()
	defer f.mu.Unlock()
	frame := f.frames[k]
	if time.Since(frame.at) > 3*time.Second {
		delete(f.frames, k)
		return nil
	}
	return frame.img
}

// A slot can be reused by the SFU. A new presenter must never inherit
// a previous presenter's frames, playback queue or pinned stream.
func (m *conference) reconcile(before, after []participant, focus stream) stream {
	var now [meetingWindows + 1]participant
	for _, p := range after {
		if p.Slot >= 0 && p.Slot < len(now) {
			now[p.Slot] = p
		}
	}
	for _, p := range before {
		if p.Slot < 0 || p.Slot >= len(now) {
			continue
		}
		next := now[p.Slot]
		changed := next.ID != p.ID
		if m.admitted.Room.Stage <= 20 && p.Slot < len(m.audio.queue) && (changed || p.Mic && !next.Mic) {
			m.audio.mu.Lock()
			m.audio.queue[p.Slot] = nil
			m.audio.mu.Unlock()
		}
		for _, screen := range []bool{false, true} {
			if !changed && (screen && next.Screen || !screen && next.Camera) {
				continue
			}
			k := stream{p.Slot, screen}
			m.frames.forget(k)
			if focus == k {
				focus = stream{-1, false}
			}
		}
	}
	return focus
}

func (m *conference) receiveVideo(track *webrtc.TrackRemote, k stream) {
	decoder, err := govpx.NewVP8Decoder(govpx.DecoderOptions{MaxWidth: 1920, MaxHeight: 1080})
	if err != nil {
		return
	}
	defer decoder.Close()
	builder := samplebuilder.New(512, &codecs.VP8Packet{}, 90000, samplebuilder.WithMaxTimeDelay(200*time.Millisecond))
	var last, pli time.Time
	for {
		pkt, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		builder.Push(pkt)
		for sample := builder.Pop(); sample != nil; sample = builder.Pop() {
			if decoder.Decode(sample.Data) != nil {
				if time.Since(pli) > time.Second {
					_ = m.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(track.SSRC())}})
					pli = time.Now()
				}
				continue
			}
			frame, ok := decoder.NextFrame()
			limit, period := 0, 80*time.Millisecond
			if (m.layout.Load() != 0 || m.design.Load() != nil) && !k.screen && int(m.pinned.Load()) != k.slot+1 {
				limit, period = 240, 160*time.Millisecond
			}
			if !ok || m.switching.Load() || time.Since(last) < period {
				continue
			}
			last = time.Now()
			m.frames.storeSized(context.Background(), k, &image.YCbCr{Y: frame.Y, Cb: frame.U, Cr: frame.V, YStride: frame.YStride, CStride: frame.UStride, Rect: image.Rect(0, 0, frame.Width, frame.Height), SubsampleRatio: image.YCbCrSubsampleRatio420}, limit)
		}
	}
}

type cameraEncoder struct {
	codec  *govpx.VP8Encoder
	target govpx.RealtimeTarget
	scaled *image.YCbCr
	next   time.Time
	output []byte
	index  uint64
}

func (e *cameraEncoder) close() {
	if e.codec != nil {
		e.codec.Close()
	}
}
func (e *cameraEncoder) packet(frame *image.YCbCr, force bool) ([]byte, error) {
	return e.encode(frame, force, cameraProfiles[0])
}

func (e *cameraEncoder) encode(frame *image.YCbCr, force bool, profile cameraProfile) ([]byte, error) {
	frame, target := e.scale(frame, profile)
	w, h := target.Width, target.Height
	if e.codec == nil {
		enc, err := govpx.NewVP8Encoder(govpx.EncoderOptions{Width: w, Height: h, FPS: target.FPS, RateControlMode: govpx.RateControlCBR, TargetBitrateKbps: target.BitrateKbps, Deadline: govpx.DeadlineRealtime, CpuUsed: -8})
		if err != nil {
			return nil, err
		}
		e.codec = enc
		e.output = make([]byte, 512<<10)
	} else if target != e.target {
		if err := e.codec.SetRealtimeTarget(target); err != nil {
			return nil, err
		}
		force = true
	}
	e.target = target
	if force || e.index%uint64(3*target.FPS) == 0 {
		e.codec.ForceKeyFrame()
	}
	src := govpx.Image{Width: w, Height: h, Y: frame.Y, U: frame.Cb, V: frame.Cr, YStride: frame.YStride, UStride: frame.CStride, VStride: frame.CStride}
	res, err := e.codec.EncodeInto(e.output, src, e.index, 1, 0)
	e.index++
	if err != nil || res.Dropped {
		return nil, err
	}
	return res.Data, nil
}
func (m *conference) webcam(ctx context.Context) error {
	var enc cameraEncoder
	defer enc.close()
	capture, cancel := context.WithCancel(ctx)
	defer cancel()
	var failure error
	err := captureCamera(capture, func(frame *image.YCbCr) {
		if capture.Err() != nil {
			return
		}
		profile := m.cameraProfile()
		if !enc.due(time.Now(), profile.fps) {
			return
		}
		data, err := enc.encode(frame, m.keyframe.Swap(false), profile)
		if err != nil {
			failure = err
			cancel()
			return
		}
		if len(data) == 0 || capture.Err() != nil || !m.camera.Load() {
			return
		}
		m.frames.store(capture, stream{m.slot, false}, frame)
		if capture.Err() != nil || !m.camera.Load() {
			return
		}
		if e := m.tracks[1].WriteSample(media.Sample{Data: data, Duration: time.Second / time.Duration(profile.fps)}); e != nil {
			failure = e
			cancel()
		}
	})
	if failure != nil {
		return failure
	}
	return err
}
