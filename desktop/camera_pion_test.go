//go:build windows || linux

package main

import (
	"context"
	"errors"
	"image"
	"testing"
	"time"

	"github.com/pion/mediadevices/pkg/frame"
	"github.com/pion/mediadevices/pkg/io/video"
	"github.com/pion/mediadevices/pkg/prop"
)

func TestCameraMode(t *testing.T) {
	modes := []prop.Media{
		{Video: prop.Video{Width: 640, Height: 480, FrameRate: 15, FrameFormat: frame.FormatZ16}},
		{Video: prop.Video{Width: 640, Height: 480, FrameRate: 5, FrameFormat: frame.FormatMJPEG}},
		{Video: prop.Video{Width: 640, Height: 480, FrameRate: 15, FrameFormat: frame.FormatYUY2}},
		{Video: prop.Video{Width: 1280, Height: 720, FrameRate: 30, FrameFormat: frame.FormatI420}},
	}
	if m, ok := cameraMode(modes); !ok || m.FrameFormat != frame.FormatYUY2 {
		t.Fatalf("camera mode = %v, %v", m, ok)
	}
	if _, ok := cameraMode(modes[:1]); ok {
		t.Fatal("depth-only device selected")
	}
}

func TestCameraI420(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	src := image.NewYCbCr(image.Rect(0, 0, 1280, 720), image.YCbCrSubsampleRatio422)
	for i := range src.Cb {
		src.Cb[i] = 92
		src.Cr[i] = 180
	}
	var acquired, released, emitted int
	reader := video.ReaderFunc(func() (image.Image, func(), error) {
		time.Sleep(10 * time.Millisecond)
		acquired++
		return src, func() { released++ }, nil
	})
	err := pumpCamera(ctx, reader, 1280, 720, func(img *image.YCbCr) {
		emitted++
		if img.Bounds() != image.Rect(0, 0, 640, 360) || img.SubsampleRatio != image.YCbCrSubsampleRatio420 {
			t.Fatalf("unexpected camera frame %v %v", img.Bounds(), img.SubsampleRatio)
		}
		if img.Cb[0] != 92 || img.Cr[0] != 180 {
			t.Fatal("wrong chroma")
		}
		cancel()
	})
	if !errors.Is(err, context.Canceled) || emitted != 1 || acquired != released {
		t.Fatalf("err=%v, emitted=%d, acquired=%d, released=%d", err, emitted, acquired, released)
	}
}
