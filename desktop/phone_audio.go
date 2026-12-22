package main

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gen2brain/malgo"
	"github.com/gotranspile/g722"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// The Tayga WebRTC gateway negotiates G.722 (16 kHz, mono). It performs
// any G.711 conversion on the SIP leg. No external ICE services.
type phoneMedia struct {
	encoder     *g722.Encoder
	tones       chan string
	pc          *webrtc.PeerConnection
	track       *webrtc.TrackLocalStaticSample
	muted, live atomic.Bool
	mix         mixer
	ctx         context.Context
	cancel      context.CancelFunc
	failed      chan error
}

func (m *phoneMedia) close() {
	m.live.Store(false)
	m.cancel()
	go m.pc.Close()
}

func (m *phoneMedia) fail(err error) {
	if m.ctx.Err() == nil {
		m.live.Store(false)
		select {
		case m.failed <- err:
		default:
		}
	}
}

func newPhoneMedia(parent context.Context, loopback bool) (*phoneMedia, error) {
	codec := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeG722, ClockRate: 8000, Channels: 1}
	var codecs webrtc.MediaEngine
	if err := codecs.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: codec, PayloadType: 9}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	var settings webrtc.SettingEngine
	settings.SetIncludeLoopbackCandidate(loopback)
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(&codecs), webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	m := &phoneMedia{encoder: g722.NewEncoder(g722.Rate64000, 0), ctx: ctx, cancel: cancel, pc: pc, failed: make(chan error, 1)}
	m.track, err = webrtc.NewTrackLocalStaticSample(codec, "voice", "tayga")
	if err != nil {
		m.close()
		return nil, err
	}
	sender, err := pc.AddTrack(m.track)
	if err != nil {
		m.close()
		return nil, err
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()
	pc.OnTrack(func(t *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		decoder := g722.NewDecoder(g722.Rate64000, 0)
		for {
			pkt, _, err := t.ReadRTP()
			if err != nil {
				return
			}
			pcm := make([]int16, 2*len(pkt.Payload))
			decoder.Decode(pcm, pkt.Payload)
			m.mix.push(0, pcm)
		}
	})
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		if s == webrtc.PeerConnectionStateFailed || s == webrtc.PeerConnectionStateDisconnected {
			m.fail(errors.New("Прервалась аудиосвязь с узлом телефонии"))
		}
	})
	return m, nil
}

func (m *phoneMedia) offer() (string, error) {
	offer, err := m.pc.CreateOffer(nil)
	if err != nil {
		return "", err
	}
	ready := webrtc.GatheringCompletePromise(m.pc)
	if err = m.pc.SetLocalDescription(offer); err != nil {
		return "", err
	}
	select {
	case <-m.ctx.Done():
		return "", m.ctx.Err()
	case <-time.After(5 * time.Second):
		return "", errors.New("Не удалось собрать адреса WebRTC")
	case <-ready:
	}
	sdp := m.pc.LocalDescription().SDP
	if !strings.Contains(sdp, "a=candidate:") {
		return "", errors.New("Нет сетевого адреса для WebRTC")
	}
	return sdp, nil
}

func (m *phoneMedia) send(pcm []byte) error {
	var samples [320]int16
	if len(pcm) != len(samples)*2 {
		return errors.New("invalid 20ms G.722 frame")
	}
	if m.live.Load() && !m.muted.Load() {
		for i := range samples {
			samples[i] = int16(binary.LittleEndian.Uint16(pcm[2*i:]))
		}
	}
	data := make([]byte, 160)
	m.encoder.Encode(data, samples[:])
	return m.track.WriteSample(media.Sample{Data: data, Duration: 20 * time.Millisecond})
}

// Keep WebRTC writes out of the system audio callback. Open both devices
// before dialing/answering and send silence until the call becomes active.
func (m *phoneMedia) audio() error {
	const frameBytes = 640
	frames := make(chan [frameBytes]byte, 4)
	var frame [frameBytes]byte
	used := 0
	ready := make(chan struct{}, 1)
	go func() {
		err := runSoundDevice(m.ctx, malgo.Duplex, 16000, ready, func(out, in []byte, n uint32) {
			m.mix.play(out, nil, n)
			for len(in) > 0 {
				k := copy(frame[used:], in)
				if !m.live.Load() || m.muted.Load() {
					clear(frame[used : used+k])
				}
				used += k
				in = in[k:]
				if used == frameBytes {
					select {
					case frames <- frame:
					default:
					}
					used = 0
				}
			}
		})
		if err != nil {
			m.fail(errors.New("Проверьте микрофон, динамики и разрешение на запись"))
		}
	}()
	select {
	case <-m.ctx.Done():
		return m.ctx.Err()
	case err := <-m.failed:
		return err
	case <-time.After(20 * time.Second):
		return errors.New("Нет ответа от аудиоустройства")
	case <-ready:
	}
	go func() {
		for {
			select {
			case <-m.ctx.Done():
				return
			case f := <-frames:
				if err := m.send(f[:]); err != nil {
					m.fail(errors.New("Не удалось передать звук"))
					return
				}
			}
		}
	}()
	return nil
}

func phoneRing(ctx context.Context) error {
	pos := 0
	return soundDevice(ctx, malgo.Playback, func(out, _ []byte, _ uint32) {
		for i := 0; i+1 < len(out); i += 2 {
			var sample int16
			if pos < 38000 {
				t := 2 * math.Pi * float64(pos) / 48000
				sample = int16(1800 * (math.Sin(440*t) + math.Sin(480*t)))
			}
			binary.LittleEndian.PutUint16(out[i:], uint16(sample))
			pos = (pos + 1) % 144000
		}
	})
}
