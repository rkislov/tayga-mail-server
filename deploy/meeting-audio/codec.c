// SPDX-License-Identifier: Apache-2.0
// One unprivileged process per direction. No addresses, accounts or SIP data.
// Input/output: one frame prefixed by a big-endian uint16 byte count. The
// WebRTC side is always signed 16-bit little-endian 48 kHz mono.
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <libavcodec/avcodec.h>
#include <libswresample/swresample.h>
#include <spandsp.h>
#include <bcg729/encoder.h>
#include <bcg729/decoder.h>
#ifdef WITH_G7221
#include <g722_1/g722_1.h>
#endif

#if __BYTE_ORDER__ != __ORDER_LITTLE_ENDIAN__
#error "This helper needs a little endian target"
#endif

enum codec { G722, G723, G729, SIREN };
static enum codec kind;
static int encode, samples, bytes, rate, bitrate, wide;
static void *state;
static AVCodecContext *av;
static AVFrame *frame;
static AVPacket *pkt;
static SwrContext *swr;

static int init_g723(void) {
    const AVCodec *c = encode ? avcodec_find_encoder(AV_CODEC_ID_G723_1)
                              : avcodec_find_decoder(AV_CODEC_ID_G723_1);
    if (!c || !(av = avcodec_alloc_context3(c)) ||
        !(frame = av_frame_alloc()) || !(pkt = av_packet_alloc())) return 0;
    av->sample_rate = rate;
    av->bit_rate = bitrate;
    av->ch_layout = (AVChannelLayout)AV_CHANNEL_LAYOUT_MONO;
    av->sample_fmt = AV_SAMPLE_FMT_S16;
    av->thread_count = 1;
    if (avcodec_open2(av, c, NULL) < 0) return 0;
    if (!encode) return 1;
    frame->format = av->sample_fmt;
    frame->sample_rate = rate;
    frame->nb_samples = samples;
    frame->ch_layout = av->ch_layout;
    return av_frame_get_buffer(frame, 0) >= 0;
}

static int init(const char *name) {
    if (!strcmp(name, "G722") && rate == 16000 && bitrate == 64000) {
        kind = G722; samples = 320; bytes = 160;
        state = encode ? (void *)g722_encode_init(NULL, bitrate, 0)
                       : (void *)g722_decode_init(NULL, bitrate, 0);
    } else if (!strcmp(name, "G729") && rate == 8000 && bitrate == 8000) {
        kind = G729; samples = 80; bytes = 10;
        state = encode ? (void *)initBcg729EncoderChannel(0)
                       : (void *)initBcg729DecoderChannel();
    } else if (!strcmp(name, "G723") && rate == 8000 && bitrate == 6300) {
        kind = G723; samples = 240; bytes = 24;
        if (!init_g723()) return 0;
        state = av;
#ifdef WITH_G7221
    } else if (!strcmp(name, "G7221") && (rate == 16000 || rate == 32000) &&
               (bitrate == 24000 || bitrate == 32000 || (rate == 32000 && bitrate == 48000))) {
        kind = SIREN; samples = rate/50; bytes = bitrate/400;
        state = encode ? (void *)g722_1_encode_init(NULL, bitrate, rate)
                       : (void *)g722_1_decode_init(NULL, bitrate, rate);
#endif
    } else return 0;
    wide = samples*48000/rate;
    AVChannelLayout mono = AV_CHANNEL_LAYOUT_MONO;
    return state && swr_alloc_set_opts2(&swr, &mono, AV_SAMPLE_FMT_S16, encode ? rate : 48000,
               &mono, AV_SAMPLE_FMT_S16, encode ? 48000 : rate, 0, NULL) >= 0 && swr_init(swr) >= 0;
}

static int convert(int16_t *out, int n, const int16_t *in, int count) {
    const uint8_t *src = (const uint8_t *)in;
    uint8_t *dst = (uint8_t *)out;
    int got = swr_convert(swr, &dst, n, &src, count);
    if (got < 0 || got > n) return 0;
    // The filter's initial group delay belongs at the start of the stream.
    if (got < n) {
        memmove(out + n-got, out, got*2);
        memset(out, 0, (n-got)*2);
    }
    return 1;
}

static int code(int16_t *pcm, uint8_t *data, int n) {
    switch (kind) {
    case G722:
        return encode ? g722_encode(state, data, pcm, samples) == bytes
                      : g722_decode(state, pcm, data, n) == samples;
    case G729:
        if (encode) {
            uint8_t count = 0;
            bcg729Encoder(state, pcm, data, &count);
            return count == bytes;
        }
        bcg729Decoder(state, data, n, 0, 0, 0, pcm);
        return 1;
#ifdef WITH_G7221
    case SIREN:
        return encode ? g722_1_encode(state, data, pcm, samples) == bytes
                      : g722_1_decode(state, pcm, data, n) == samples;
#endif
    case G723:
        av_packet_unref(pkt);
        if (encode) {
            if (av_frame_make_writable(frame) < 0) return 0;
            memcpy(frame->data[0], pcm, samples*2);
            if (avcodec_send_frame(av, frame) < 0 || avcodec_receive_packet(av, pkt) < 0 ||
                    pkt->size != bytes) return 0;
            memcpy(data, pkt->data, bytes);
            return 1;
        }
        if (av_new_packet(pkt, n) < 0) return 0;
        memcpy(pkt->data, data, n);
        if (avcodec_send_packet(av, pkt) < 0 || avcodec_receive_frame(av, frame) < 0 ||
                frame->nb_samples != samples || frame->ch_layout.nb_channels != 1 ||
                (frame->format != AV_SAMPLE_FMT_S16P && frame->format != AV_SAMPLE_FMT_S16)) return 0;
        memcpy(pcm, frame->data[0], samples*2);
        return 1;
    default: return 0;
    }
}

int main(int argc, char **argv) {
    if (argc == 2 && !strcmp(argv[1], "--probe")) {
        if (!avcodec_find_encoder(AV_CODEC_ID_G723_1) ||
            !avcodec_find_decoder(AV_CODEC_ID_G723_1)) return 1;
#ifdef WITH_G7221
        puts("tayga-pcm48-v1 G722 G723 G729 G7221");
#else
        puts("tayga-pcm48-v1 G722 G723 G729");
#endif
        return 0;
    }
    if (argc != 5 || (strcmp(argv[1], "encode") && strcmp(argv[1], "decode"))) return 2;
    encode = !strcmp(argv[1], "encode");
    rate = atoi(argv[3]);
    bitrate = atoi(argv[4]);
    if (!init(argv[2])) return 3;
    int16_t audio[1440], pcm[640];
    uint8_t wire[160], header[2];
    while (fread(header, 1, 2, stdin) == 2) {
        int n = (int)header[0]*256 + header[1];
        if (encode) {
            if (n != wide*2 || fread(audio, 2, wide, stdin) != (size_t)wide ||
                !convert(pcm, samples, audio, wide) || !code(pcm, wire, 0)) return 4;
        } else {
            if ((n != bytes && !(kind == G723 && n == 20)) ||
                fread(wire, 1, n, stdin) != (size_t)n ||
                (kind == G723 && (wire[0]&3) != (n == 20)) ||
                !code(pcm, wire, n) || !convert(audio, wide, pcm, samples)) return 5;
        }
        size_t size = encode ? bytes : wide*2;
        header[0] = size >> 8; header[1] = size & 255;
        const void *out = encode ? (void *)wire : (void *)audio;
        if (fwrite(header, 1, 2, stdout) != 2 || fwrite(out, 1, size, stdout) != size ||
            fflush(stdout)) return 6;
    }
    swr_free(&swr);
    avcodec_free_context(&av);
    av_frame_free(&frame);
    av_packet_free(&pkt);
    return 0;
}
