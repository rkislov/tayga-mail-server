package main

import (
	"context"
	"errors"
	"image"
	"time"
)

const cameraPeriod = time.Second / 15

var (
	cameraInUse          = make(chan struct{}, 1)
	errCameraUnavailable = errors.New("Камера недоступна. Проверьте подключение и разрешения.")
)

// captureCamera streams even-sized I420 frames with a maximum size of 640x480.
// The frame is borrowed until emit returns. Serialize close/open on rapid toggles.
func captureCamera(ctx context.Context, emit func(*image.YCbCr)) error {
	select {
	case cameraInUse <- struct{}{}:
		defer func() { <-cameraInUse }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return readCamera(ctx, emit)
}
