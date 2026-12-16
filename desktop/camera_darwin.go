package main

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework AVFoundation -framework Foundation -framework CoreMedia -framework CoreVideo
#import <AVFoundation/AVFoundation.h>

// Use AVFoundation directly: no device discovery or permission request on
// application startup. Never queue stale frames behind a slow video encoder.
@interface TaygaCamera : NSObject <AVCaptureVideoDataOutputSampleBufferDelegate> {
    @public CVPixelBufferRef latest;
}
@property(strong) AVCaptureSession *session;
@property(strong) AVCaptureVideoDataOutput *output;
@end

@implementation TaygaCamera
- (void)captureOutput:(AVCaptureOutput *)output didOutputSampleBuffer:(CMSampleBufferRef)sample fromConnection:(AVCaptureConnection *)connection {
    CVPixelBufferRef frame = CMSampleBufferGetImageBuffer(sample);
    if (!frame) return;
    @synchronized(self) {
        if (latest) CVPixelBufferRelease(latest);
        latest = CVPixelBufferRetain(frame);
    }
}
- (void)dealloc {
    if (latest) CVPixelBufferRelease(latest);
}
@end

static int taygaCameraPermission(int prompt) {
    @autoreleasepool {
        if (prompt && ![NSBundle.mainBundle objectForInfoDictionaryKey:@"NSCameraUsageDescription"])
            return -2;
        AVAuthorizationStatus status = [AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeVideo];
        if (status == AVAuthorizationStatusNotDetermined) {
            if (prompt) [AVCaptureDevice requestAccessForMediaType:AVMediaTypeVideo completionHandler:^(BOOL granted){}];
            return 0;
        }
        return status == AVAuthorizationStatusAuthorized ? 1 : -1;
    }
}

static void *taygaCameraOpen(void) {
    @autoreleasepool {
        AVCaptureDevice *device = [AVCaptureDevice defaultDeviceWithMediaType:AVMediaTypeVideo];
        if (!device) return NULL;
        AVCaptureDeviceInput *input = [AVCaptureDeviceInput deviceInputWithDevice:device error:NULL];
        if (!input) return NULL;
        TaygaCamera *cam = [TaygaCamera new];
        cam.session = [AVCaptureSession new];
        if (![cam.session canAddInput:input]) return NULL;
        [cam.session addInput:input];
        if ([cam.session canSetSessionPreset:AVCaptureSessionPreset640x480]) {
            cam.session.sessionPreset = AVCaptureSessionPreset640x480;
        }
        cam.output = [AVCaptureVideoDataOutput new];
        if (![cam.session canAddOutput:cam.output]) return NULL;
        [cam.session addOutput:cam.output];
        cam.output.alwaysDiscardsLateVideoFrames = YES;
        NSNumber *format = @(kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange);
        if (![cam.output.availableVideoCVPixelFormatTypes containsObject:format]) return NULL;
        cam.output.videoSettings = @{
            (id)kCVPixelBufferPixelFormatTypeKey: format,
            (id)kCVPixelBufferWidthKey: @640,
            (id)kCVPixelBufferHeightKey: @480,
        };
        [cam.output setSampleBufferDelegate:cam queue:dispatch_queue_create("ru.tayga.camera", DISPATCH_QUEUE_SERIAL)];
        [cam.session startRunning];
        return (__bridge_retained void *)cam;
    }
}

static void taygaCameraClose(void *ptr) {
    @autoreleasepool {
        TaygaCamera *cam = (__bridge_transfer TaygaCamera *)ptr;
        [cam.output setSampleBufferDelegate:nil queue:NULL];
        [cam.session stopRunning];
    }
}

static int taygaCameraRead(void *ptr, uint8_t *y, uint8_t *cb, uint8_t *cr) {
    TaygaCamera *cam = (__bridge TaygaCamera *)ptr;
    CVPixelBufferRef frame;
    @synchronized(cam) {
        frame = cam->latest;
        cam->latest = NULL;
    }
    if (!frame) return 0;
    if (CVPixelBufferGetWidth(frame) != 640 || CVPixelBufferGetHeight(frame) != 480 ||
        CVPixelBufferGetPixelFormatType(frame) != kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange ||
        CVPixelBufferLockBaseAddress(frame, kCVPixelBufferLock_ReadOnly) != kCVReturnSuccess) {
        CVPixelBufferRelease(frame);
        return -1;
    }
    // NV12 rows can contain trailing padding. Copy only their visible area.
    const uint8_t *luma = CVPixelBufferGetBaseAddressOfPlane(frame,0);
    const uint8_t *uv = CVPixelBufferGetBaseAddressOfPlane(frame,1);
    size_t yStride = CVPixelBufferGetBytesPerRowOfPlane(frame,0);
    size_t uvStride = CVPixelBufferGetBytesPerRowOfPlane(frame,1);
    for (int row = 0; row < 480; ++row)
        memcpy(y + row*640, luma + row*yStride, 640);
    for (int row = 0; row < 240; ++row) {
        for (int col = 0; col < 320; ++col) {
            *cb++ = uv[row*uvStride + col*2];
            *cr++ = uv[row*uvStride + col*2 + 1];
        }
    }
    CVPixelBufferUnlockBaseAddress(frame, kCVPixelBufferLock_ReadOnly);
    CVPixelBufferRelease(frame);
    return 1;
}
*/
import "C"

import (
	"context"
	"errors"
	"image"
	"time"
	"unsafe"
)

func readCamera(ctx context.Context, emit func(*image.YCbCr)) error {
	tick := time.NewTicker(cameraPeriod)
	defer tick.Stop()
	for status := C.taygaCameraPermission(1); status != 1; status = C.taygaCameraPermission(0) {
		if status == -2 {
			return errors.New("Для доступа к камере запустите «Тайгу» из пакета .app.")
		}
		if status < 0 {
			return errors.New("Разрешите «Тайге» доступ к камере в настройках конфиденциальности macOS.")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cam := C.taygaCameraOpen()
	if cam == nil {
		return errCameraUnavailable
	}
	defer C.taygaCameraClose(cam)
	frame := image.NewYCbCr(image.Rect(0, 0, 640, 480), image.YCbCrSubsampleRatio420)
	y := (*C.uint8_t)(unsafe.Pointer(&frame.Y[0]))
	cb := (*C.uint8_t)(unsafe.Pointer(&frame.Cb[0]))
	cr := (*C.uint8_t)(unsafe.Pointer(&frame.Cr[0]))
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case now := <-tick.C:
			switch C.taygaCameraRead(cam, y, cb, cr) {
			case -1:
				return errCameraUnavailable
			case 0:
				if now.Sub(last) > 5*time.Second {
					return errCameraUnavailable
				}
			case 1:
				if ctx.Err() == nil {
					emit(frame)
				}
				last = now
			}
		}
	}
}
