// SPDX-License-Identifier: Apache-2.0
//go:build darwin && cgo

#include <VideoToolbox/VideoToolbox.h>
#include <dispatch/dispatch.h>
#include <stdlib.h>
#include <string.h>
#include "native_vt.h"

// Each connection owns a decoder and an encoder. The synchronous decode
// and per-picture completion fence keep at most one frame in flight.
// Raw planes stay in CVPixelBuffers and never cross the Go boundary.
struct tg_vt {
    VTDecompressionSessionRef decoder;
    CMVideoFormatDescriptionRef format;
    VTCompressionSessionRef encoder;
    CVImageBufferRef image;
    CMSampleBufferRef sample;
    dispatch_semaphore_t ready;
    OSStatus status;
    int64_t frame;
    int width;
    int hevc_input;
};

static CFDictionaryRef require_hardware(CFStringRef key) {
    const void *keys[] = { key }, *values[] = { kCFBooleanTrue };
    return CFDictionaryCreate(NULL, keys, values, 1, &kCFTypeDictionaryKeyCallBacks,
                              &kCFTypeDictionaryValueCallBacks);
}

static void release_decoder(tg_vt *v) {
    if (v->decoder) {
        VTDecompressionSessionInvalidate(v->decoder);
        CFRelease(v->decoder);
        v->decoder = NULL;
    }
    if (v->format) {
        CFRelease(v->format);
        v->format = NULL;
    }
}

static void release_encoder(tg_vt *v) {
    if (v->encoder) {
        VTCompressionSessionInvalidate(v->encoder);
        CFRelease(v->encoder);
        v->encoder = NULL;
    }
}

tg_vt *tg_vt_new(int hevc) {
    tg_vt *v = calloc(1, sizeof(*v));
    if (v) {
        v->hevc_input = hevc;
        v->ready = dispatch_semaphore_create(0);
        if (!v->ready) {
            free(v);
            return NULL;
        }
    }
    return v;
}

void tg_vt_free(tg_vt *v) {
    release_decoder(v);
    release_encoder(v);
    if (v->image) CFRelease(v->image);
    if (v->sample) CFRelease(v->sample);
    dispatch_release(v->ready);
    free(v);
}

static void decoded(void *ref, void *token, OSStatus status, VTDecodeInfoFlags flags,
                    CVImageBufferRef image, CMTime pts, CMTime duration) {
    tg_vt *v = ref;
    v->status = status;
    if (!status && image && !(flags & kVTDecodeInfo_FrameDropped))
        v->image = CVBufferRetain(image);
}

int tg_vt_format(tg_vt *v, const uint8_t *vps, int nv, const uint8_t *sps, int ns,
                 const uint8_t *pps, int np) {
    const uint8_t *params[] = { vps, sps, pps };
    size_t sizes[] = { nv, ns, np };
    CMVideoFormatDescriptionRef fmt = NULL;
    OSStatus s;
    if (v->hevc_input)
        s = CMVideoFormatDescriptionCreateFromHEVCParameterSets(NULL, 3, params, sizes, 4, NULL, &fmt);
    else
        s = CMVideoFormatDescriptionCreateFromH264ParameterSets(NULL, 2, params+1, sizes+1, 4, &fmt);
    if (s) return s;
    CMVideoDimensions dim = CMVideoFormatDescriptionGetDimensions(fmt);
    if (dim.width <= 0 || dim.height <= 0 || (int64_t)dim.width * dim.height > 8294400) {
        CFRelease(fmt);
        return -1;
    }
    if (v->decoder && VTDecompressionSessionCanAcceptFormatDescription(v->decoder, fmt)) {
        CFRelease(v->format);
        v->format = fmt;
        return 0;
    }
    release_decoder(v);
    v->format = fmt;
    VTDecompressionOutputCallbackRecord cb = { decoded, v };
    CFDictionaryRef spec = require_hardware(kVTVideoDecoderSpecification_RequireHardwareAcceleratedVideoDecoder);
    s = VTDecompressionSessionCreate(NULL, fmt, spec, NULL, &cb, &v->decoder);
    CFRelease(spec);
    if (!s) VTSessionSetProperty(v->decoder, kVTDecompressionPropertyKey_RealTime, kCFBooleanTrue);
    return s;
}

static void encoded(void *ref, void *token, OSStatus status, VTEncodeInfoFlags flags,
                    CMSampleBufferRef sample) {
    tg_vt *v = ref;
    v->status = status;
    if (!status && sample && !(flags & kVTEncodeInfo_FrameDropped)) {
        CFRetain(sample);
        v->sample = sample;
    }
    dispatch_semaphore_signal(v->ready);
}

static int set_number(VTCompressionSessionRef enc, CFStringRef key, int value) {
    CFNumberRef n = CFNumberCreate(NULL, kCFNumberIntType, &value);
    OSStatus s = VTSessionSetProperty(enc, key, n);
    CFRelease(n);
    return s;
}

static int configure(tg_vt *v, int w, int h, int rate, int peak) {
    if (v->encoder && v->width == w) return 0;
    // Keep the decoder's reference frames on a quality change. In particular
    // we never need a second decoder, a new process or a second RTP socket.
    release_encoder(v);
    CFDictionaryRef spec = require_hardware(kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder);
    CMVideoCodecType codec = v->hevc_input ? kCMVideoCodecType_H264 : kCMVideoCodecType_HEVC;
    OSStatus s = VTCompressionSessionCreate(NULL, w, h, codec, spec, NULL, NULL, encoded, v, &v->encoder);
    CFRelease(spec);
    if (s) return s;
    VTCompressionSessionRef enc = v->encoder;
    CFStringRef profile = v->hevc_input ? kVTProfileLevel_H264_Baseline_3_1 : kVTProfileLevel_HEVC_Main_AutoLevel;
    if ((s = VTSessionSetProperty(enc, kVTCompressionPropertyKey_RealTime, kCFBooleanTrue)) ||
        (s = VTSessionSetProperty(enc, kVTCompressionPropertyKey_AllowFrameReordering, kCFBooleanFalse)) ||
        (s = VTSessionSetProperty(enc, kVTCompressionPropertyKey_ProfileLevel, profile)) ||
        (s = set_number(enc, kVTCompressionPropertyKey_AverageBitRate, rate)) ||
        (s = set_number(enc, kVTCompressionPropertyKey_ExpectedFrameRate, 30)) ||
        (s = set_number(enc, kVTCompressionPropertyKey_MaxKeyFrameInterval, 30))) return s;
    if (__builtin_available(macOS 11.0, *))
        VTSessionSetProperty(enc, kVTCompressionPropertyKey_PrioritizeEncodingSpeedOverQuality, kCFBooleanTrue);
    int one = 1, bytes = peak / 8;
    CFNumberRef count = CFNumberCreate(NULL, kCFNumberIntType, &bytes);
    CFNumberRef duration = CFNumberCreate(NULL, kCFNumberIntType, &one);
    const void *pair[] = { count, duration };
    CFArrayRef limits = CFArrayCreate(NULL, pair, 2, &kCFTypeArrayCallBacks);
    s = VTSessionSetProperty(enc, kVTCompressionPropertyKey_DataRateLimits, limits);
    CFRelease(limits);
    CFRelease(count);
    CFRelease(duration);
    if (s) return s;
    v->width = w;
    return VTCompressionSessionPrepareToEncodeFrames(enc);
}

int tg_vt_picture(tg_vt *v, const uint8_t *input, int n, int w, int h, int rate, int peak) {
    if (!v->decoder || v->sample || v->image) return -1;
    OSStatus s = configure(v, w, h, rate, peak);
    if (s) return s;
    CMBlockBufferRef block = NULL;
    CMSampleBufferRef data = NULL;
    // The compressed bytes must be owned by CoreMedia, including when a
    // hardware decoder retains the input beyond DecodeFrame.
    s = CMBlockBufferCreateWithMemoryBlock(NULL, NULL, n, NULL, NULL, 0, n, 0, &block);
    if (s) return s;
    s = CMBlockBufferReplaceDataBytes(input, block, 0, n);
    CMTime pts = CMTimeMake(v->frame++, 30);
    CMSampleTimingInfo timing = { CMTimeMake(1,30), pts, kCMTimeInvalid };
    size_t size = n;
    if (!s) s = CMSampleBufferCreateReady(NULL, block, v->format, 1, 1, &timing, 1, &size, &data);
    CFRelease(block);
    if (s) return s;
    v->status = 0;
    s = VTDecompressionSessionDecodeFrame(v->decoder, data, 0, NULL, NULL);
    CFRelease(data);
    if (s || v->status || !v->image) return s ? s : (v->status ? v->status : -2);
    s = VTCompressionSessionEncodeFrame(v->encoder, v->image, pts, timing.duration, NULL, NULL, NULL);
    CFRelease(v->image);
    v->image = NULL;
    if (s) return s;
    // B-frames are disabled. Wait for this callback, never flush the
    // hardware pipeline on each frame. Invalidate before freeing state.
    if (dispatch_semaphore_wait(v->ready, dispatch_time(DISPATCH_TIME_NOW, 2*NSEC_PER_SEC)))
        return -6;
    if (v->status || !v->sample) return v->status ? v->status : -3;
    CMBlockBufferRef result = CMSampleBufferGetDataBuffer(v->sample);
    if (!result || CMBlockBufferGetDataLength(result) > (2<<20)) return -4;
    return (int)CMBlockBufferGetDataLength(result);
}

// Convert length-prefixed output to Annex B. Headers are included on every
// independently decodable picture so a switch needs no out-of-band update.
int tg_vt_output(tg_vt *v, uint8_t *out, int capacity) {
    if (!v->sample) return -1;
    CMBlockBufferRef buf = CMSampleBufferGetDataBuffer(v->sample);
    CMFormatDescriptionRef fmt = CMSampleBufferGetFormatDescription(v->sample);
    CFArrayRef a = CMSampleBufferGetSampleAttachmentsArray(v->sample, false);
    int sync = !a || !CFArrayGetCount(a) ||
        CFDictionaryGetValue(CFArrayGetValueAtIndex(a, 0), kCMSampleAttachmentKey_NotSync) != kCFBooleanTrue;
    size_t pos = 0;
    if (sync) {
        size_t count = 1;
        for (size_t i = 0; i < count; ++i) {
            const uint8_t *param = NULL;
            size_t len = 0;
            int prefix = 0;
            OSStatus s = v->hevc_input ?
                CMVideoFormatDescriptionGetH264ParameterSetAtIndex(fmt, i, &param, &len, &count, &prefix) :
                CMVideoFormatDescriptionGetHEVCParameterSetAtIndex(fmt, i, &param, &len, &count, &prefix);
            if (s || prefix != 4 || !len || len > 65536 || pos + len + 4 > (size_t)capacity) return -2;
            memcpy(out+pos, "\0\0\0\1", 4);
            memcpy(out+pos+4, param, len);
            pos += len + 4;
        }
    }
    size_t len = CMBlockBufferGetDataLength(buf);
    if (pos+len > (size_t)capacity || CMBlockBufferCopyDataBytes(buf, 0, len, out+pos)) return -3;
    size_t end = pos+len;
    while (pos < end) {
        if (end-pos < 4) return -4;
        uint32_t n;
        memcpy(&n, out+pos, 4);
        n = CFSwapInt32BigToHost(n);
        if (!n || n > end-pos-4) return -5;
        memcpy(out+pos, "\0\0\0\1", 4);
        pos += 4+n;
    }
    CFRelease(v->sample);
    v->sample = NULL;
    return (int)end;
}
