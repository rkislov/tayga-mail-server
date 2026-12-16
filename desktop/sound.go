package main

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"
	"time"

	"github.com/gen2brain/malgo"
	"github.com/pion/opus"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// 20 ms of signed mono PCM at 48 kHz. Keep the native audio callback free
// of codec, networking, and disk work, even if a device changes period.
const pcmBytes = 960 * 2

type mixer struct {
	mu    sync.Mutex
	queue [20][]int16
}

func (mix *mixer) receive(t *webrtc.TrackRemote, slot int) {
	dec, err := opus.NewDecoderWithOutput(48000, 1)
	if err != nil {
		return
	}
	pcm := make([]int16, 5760)
	for {
		p, _, e := t.ReadRTP()
		if e != nil {
			return
		}
		n, e := dec.DecodeToInt16(p.Payload, pcm)
		if e != nil {
			continue
		}
		mix.push(slot, pcm[:n])
	}
}
func (mix *mixer) push(slot int, samples []int16) {
	mix.mu.Lock()
	defer mix.mu.Unlock()
	q := append(mix.queue[slot], samples...)
	// Discard latency instead of allowing an unbounded speaker backlog.
	mix.queue[slot] = q[max(0, len(q)-5760):]
}
func (mix *mixer) play(out, _ []byte, _ uint32) {
	mix.mu.Lock()
	defer mix.mu.Unlock()
	for j := 0; j < len(out)/2; j++ {
		sum := 0
		for _, q := range mix.queue {
			if j < len(q) {
				sum += int(q[j])
			}
		}
		binary.LittleEndian.PutUint16(out[2*j:], uint16(max(-32768, min(32767, sum))))
	}
	for i, q := range mix.queue {
		mix.queue[i] = q[min(len(q), len(out)/2):]
	}
}

func soundDevice(ctx context.Context, kind malgo.DeviceType, data malgo.DataProc) error {
	return runSoundDevice(ctx, kind, 48000, nil, data)
}
func runSoundDevice(ctx context.Context, kind malgo.DeviceType, rate uint32, ready chan<- struct{}, data malgo.DataProc) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	backend, err := malgo.InitContext(nil, malgo.ContextConfig{}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = backend.Uninit(); backend.Free() }()
	config := malgo.DefaultDeviceConfig(kind)
	config.Capture.Format, config.Playback.Format = malgo.FormatS16, malgo.FormatS16
	config.Capture.Channels, config.Playback.Channels = 1, 1
	config.SampleRate = rate
	config.PeriodSizeInFrames = rate / 50
	config.Alsa.NoMMap = 1
	stopped := make(chan struct{}, 1)
	dev, err := malgo.InitDevice(backend.Context, config, malgo.DeviceCallbacks{Data: data, Stop: func() {
		select {
		case stopped <- struct{}{}:
		default:
		}
	}})
	if err != nil {
		return err
	}
	defer dev.Uninit()
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = dev.Start(); err != nil {
		return err
	}
	if ready != nil {
		ready <- struct{}{}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-stopped:
		return errors.New("Аудиоустройство отключено")
	}
}

func newVoiceEncoder() (*opus.Encoder, error) {
	return opus.NewEncoder(opus.WithSampleRate(48000), opus.WithChannels(1), opus.WithBitrate(32000), opus.WithApplication(opus.ApplicationVoIP))
}
func (m *conference) microphone(ctx context.Context) error {
	enc, err := newVoiceEncoder()
	if err != nil {
		return err
	}
	capture, stop := context.WithCancel(ctx)
	defer stop()
	frames := make(chan [pcmBytes]byte, 4)
	var frame [pcmBytes]byte
	used := 0
	callback := func(_ []byte, in []byte, _ uint32) {
		for len(in) > 0 {
			n := copy(frame[used:], in)
			used += n
			in = in[n:]
			if used == len(frame) {
				select {
				case frames <- frame:
				default:
				}
				used = 0
			}
		}
	}
	done := make(chan error, 1)
	go func() { done <- soundDevice(capture, malgo.Capture, callback) }()
	packet := make([]byte, 1500)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-done:
			return err
		case frame := <-frames:
			n, err := enc.Encode(frame[:], packet)
			if err != nil {
				return err
			}
			if ctx.Err() == nil && m.mic.Load() {
				if err = m.tracks[0].WriteSample(media.Sample{Data: packet[:n], Duration: 20 * time.Millisecond}); err != nil {
					return err
				}
			}
		}
	}
}
