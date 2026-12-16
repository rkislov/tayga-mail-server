package main

import (
	"image"
	"image/draw"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/thesyncim/govpx"
	xdraw "golang.org/x/image/draw"
)

// VGA/15 is the maximum of the existing native capture paths. The encoder
// controls the uplink, independent of the local preview and incoming streams.
type cameraProfile struct{ width, fps, kbps int }

var cameraProfiles = [...]cameraProfile{
	{640, 15, 550}, {480, 12, 340}, {320, 10, 180}, {240, 7, 110}, {160, 5, 64},
}

type cameraQuality struct{ penalty atomic.Int32 }

// Only the camera sender's RTCP reader owns this history. A quiet source
// may get repeated reports without new RTP and must not recover on those.
type cameraReports struct {
	seen    bool
	highest uint32
	clean   int
}

func (r *cameraReports) observe(q *cameraQuality, ssrc uint32, rr *rtcp.ReceiverReport) {
	for _, block := range rr.Reports {
		if block.SSRC != ssrc || r.seen && int32(block.LastSequenceNumber-r.highest) <= 0 {
			continue
		}
		r.seen, r.highest = true, block.LastSequenceNumber
		// FractionLost is in 1/256 units, VP8 jitter in 90 kHz clock ticks.
		switch {
		case block.FractionLost >= 21 || block.Jitter >= 9000:
			q.penalty.Store(min(int32(len(cameraProfiles)-1), q.penalty.Load()+1))
			r.clean = 0
		case block.FractionLost <= 5 && block.Jitter <= 3600:
			r.clean++
			if r.clean >= 4 {
				q.penalty.Store(max(0, q.penalty.Load()-1))
				r.clean = 0
			}
		default:
			r.clean = 0
		}
		return
	}
}

func (m *conference) cameraProfile() cameraProfile {
	n := int(m.layout.Load())
	if design := m.design.Load(); design != nil {
		n = design.count()
	}
	floor := 0
	switch {
	case n >= 100:
		floor = 2
	case n >= 20:
		floor = 1
	}
	return cameraProfiles[min(len(cameraProfiles)-1, floor+int(m.quality.penalty.Load()))]
}

// Pace against capture time, not the number of callback invocations. Carry
// the fractional remainder for e.g. 10 fps on a 15 fps source. Never catch
// up with a burst after a stall. Skipped frames do not consume pending PLIs.
func (e *cameraEncoder) due(now time.Time, fps int) bool {
	period := time.Second / time.Duration(fps)
	if e.target.FPS == fps && now.Add(2*time.Millisecond).Before(e.next) {
		return false
	}
	if e.target.FPS != fps || now.Sub(e.next) >= period {
		e.next = now
	}
	e.next = e.next.Add(period)
	return true
}

func (e *cameraEncoder) scale(src *image.YCbCr, profile cameraProfile) (*image.YCbCr, govpx.RealtimeTarget) {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	tw, th := w, h
	if w > profile.width {
		tw, th = profile.width, max(2, (h*profile.width/w)&^1)
	}
	target := govpx.RealtimeTarget{Width: tw, Height: th, FPS: profile.fps, BitrateKbps: profile.kbps}
	if tw == w && th == h {
		return src, target
	}
	if e.scaled == nil || e.scaled.Rect.Dx() != tw || e.scaled.Rect.Dy() != th {
		e.scaled = image.NewYCbCr(image.Rect(0, 0, tw, th), image.YCbCrSubsampleRatio420)
	}
	// Native capture provides even I420. Work directly with all three planes
	// to avoid a full-frame RGB conversion and reuse the downsampled buffer.
	dst := e.scaled
	scale := func(out, in []byte, os, is, div int) {
		d := image.Gray{Pix: out, Stride: os, Rect: image.Rect(0, 0, tw/div, th/div)}
		s := image.Gray{Pix: in, Stride: is, Rect: image.Rect(0, 0, w/div, h/div)}
		xdraw.NearestNeighbor.Scale(&d, d.Rect, &s, s.Rect, draw.Src, nil)
	}
	scale(dst.Y, src.Y, dst.YStride, src.YStride, 1)
	scale(dst.Cb, src.Cb, dst.CStride, src.CStride, 2)
	scale(dst.Cr, src.Cr, dst.CStride, src.CStride, 2)
	return dst, target
}
