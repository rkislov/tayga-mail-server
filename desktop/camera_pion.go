//go:build windows || linux

package main

import (
	"context"
	"image"
	"runtime"
	"sort"
	"time"

	"github.com/pion/mediadevices/pkg/driver"
	"github.com/pion/mediadevices/pkg/driver/camera"
	"github.com/pion/mediadevices/pkg/frame"
	"github.com/pion/mediadevices/pkg/io/video"
	"github.com/pion/mediadevices/pkg/prop"
)

// Prefer standard VGA at 15 fps. Some DirectShow devices omit the rate, and
// some cameras offer only HD resolutions, which we can downscale after capture.
func cameraMode(modes []prop.Media) (prop.Media, bool) {
	var best prop.Media
	bestCost := 1 << 30
	for _, m := range modes {
		if m.FrameFormat == frame.FormatZ16 || m.Width < 2 || m.Height < 2 ||
			m.Width > 4096 || m.Height > 2160 || (m.Width|m.Height)&1 != 0 {
			continue
		}
		cost := max(m.Width-640, 640-m.Width) + max(m.Height-480, 480-m.Height)
		if m.FrameRate > 0 {
			cost += int(max(m.FrameRate-15, 15-m.FrameRate))
			if m.FrameRate < 12 {
				cost += 960
			}
		}
		if m.FrameFormat == frame.FormatMJPEG {
			cost += 10
		}
		if cost < bestCost {
			best, bestCost = m, cost
		}
	}
	return best, bestCost < 1<<30
}

func readCamera(ctx context.Context, emit func(*image.YCbCr)) error {
	// DirectShow initializes COM on this thread. Release resources on it too.
	if runtime.GOOS == "windows" {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
	}
	camera.SetCloseOnExec(true)
	manager := driver.GetManager()
	// Rescan so devices plugged in since startup are available. The Windows
	// backend appends devices, whereas the Linux backend resets the registry.
	for _, d := range manager.Query(driver.FilterDeviceType(driver.Camera)) {
		manager.Delete(d.ID())
	}
	camera.Initialize()
	devices := manager.Query(driver.FilterDeviceType(driver.Camera))
	sort.Slice(devices, func(i, j int) bool {
		a, b := devices[i].Info(), devices[j].Info()
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		return a.Label < b.Label
	})
	for _, d := range devices {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := d.Open(); err != nil {
			continue
		}
		m, ok := cameraMode(d.Properties())
		if !ok || ctx.Err() != nil {
			d.Close()
			continue
		}
		r, err := d.(driver.VideoRecorder).VideoRecord(m)
		if err != nil {
			// VideoRecord closes the adapter on failure.
			continue
		}
		defer d.Close()
		return pumpCamera(ctx, r, m.Width, m.Height, emit)
	}
	return errCameraUnavailable
}

func pumpCamera(ctx context.Context, r video.Reader, w, h int, emit func(*image.YCbCr)) error {
	// Keep ownership of both the capture and conversion buffers. The Pion
	// transforms do not forward their upstream release callbacks.
	var raw, planar image.Image
	converter := video.ToI420(video.ReaderFunc(func() (image.Image, func(), error) {
		return raw, func() {}, nil
	}))
	var scaler video.Reader
	if w > 640 || h > 480 {
		outW, outH := 640, (h*640/w)&^1
		if w*480 < h*640 {
			outW, outH = (w*480/h)&^1, 480
		}
		if outW == 0 || outH == 0 {
			return errCameraUnavailable
		}
		scaler = video.Scale(outW, outH, video.ScalerFastNearestNeighbor)(video.ReaderFunc(func() (image.Image, func(), error) {
			return planar, func() {}, nil
		}))
	}
	tick := time.NewTicker(cameraPeriod)
	defer tick.Stop()
	for ctx.Err() == nil {
		img, release, err := r.Read()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errCameraUnavailable
		}
		// Drop excess frames before pixel conversion.
		select {
		case <-tick.C:
		default:
			release()
			continue
		}
		if img.Bounds() != image.Rect(0, 0, w, h) {
			release()
			return errCameraUnavailable
		}
		raw = img
		converted, done, err := converter.Read()
		if err == nil && scaler != nil {
			planar = converted
			converted, _, err = scaler.Read()
		}
		if err == nil && ctx.Err() == nil {
			emit(converted.(*image.YCbCr))
		}
		done()
		release()
		if err != nil {
			return errCameraUnavailable
		}
	}
	return ctx.Err()
}
