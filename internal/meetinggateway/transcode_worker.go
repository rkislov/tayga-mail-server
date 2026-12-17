// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/pion/rtp"
)

type WorkerConfig struct {
	NativeVT         bool         `json:"native_videotoolbox,omitempty"`
	SharedHost       bool         `json:"shared_host,omitempty"`
	HardwareScale169 bool         `json:"hardware_scale_16_9,omitempty"`
	Listen           string       `json:"listen"`
	TLS              TranscodeTLS `json:"tls"`
	GatewayName      string       `json:"gateway_name"`
	FFmpeg           string       `json:"video_ffmpeg"`
	Streams          int          `json:"streams"`
	Direction        string       `json:"direction,omitempty"`
	Accelerator      string       `json:"accelerator,omitempty"`
	HWDecode         bool         `json:"hardware_decode,omitempty"`
}

func (cfg WorkerConfig) validate() error {
	if _, ok := endpoint(cfg.Listen); !ok || cfg.GatewayName == "" || cfg.Streams < 1 || cfg.Streams > maxWorkerStreams || !validDirection(cfg.Direction) {
		return errors.New("invalid worker listen address, identity, stream limit or direction")
	}
	st, e := os.Stat(cfg.FFmpeg)
	if e != nil || !filepath.IsAbs(cfg.FFmpeg) || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 {
		return errors.New("worker needs absolute FFmpeg executable")
	}
	if cfg.NativeVT && (!nativeVTAvailable || !cfg.HardwareScale169) {
		return errors.New("native_videotoolbox requires macOS with cgo and hardware_scale_16_9")
	}
	if cfg.HardwareScale169 && (cfg.Accelerator != "videotoolbox" || !cfg.HWDecode || cfg.Direction == "decode") {
		return errors.New("hardware_scale_16_9 requires an encoding VideoToolbox node with hardware_decode")
	}
	switch cfg.Accelerator {
	case "", "cpu":
		if cfg.HWDecode {
			return errors.New("hardware_decode requires a hardware backend")
		}
	case "nvenc", "videotoolbox":
		if cfg.Direction == "decode" && !cfg.HWDecode {
			return errors.New("decode-only hardware worker needs hardware_decode")
		}
	default:
		return errors.New("unsupported video accelerator")
	}
	return nil
}

// Check the encoder by actually sending frames. A build may advertise hardware
// support on a machine without an accessible GPU or driver.
func (cfg WorkerConfig) probe(parent context.Context) error {
	if cfg.Accelerator == "" || cfg.Accelerator == "cpu" {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	for _, out := range []string{avcCodec, hevcCodec} {
		format := "h264"
		name := "h264"
		profile := "baseline"
		if out == hevcCodec {
			format = "hevc"
			name = "hevc"
			profile = "main"
		}
		frames := "5"
		if cfg.NativeVT {
			frames = "1"
		}
		args := []string{"-v", "error", "-nostdin", "-f", "lavfi", "-i", "color=s=1280x720:r=30", "-frames:v", frames, "-pix_fmt", "yuv420p", "-c:v", name + "_" + cfg.Accelerator, "-profile:v", profile, "-bf", "0", "-b:v", "1600k"}
		if cfg.Accelerator == "videotoolbox" {
			args = append(args, "-realtime", "1", "-allow_sw", "0", "-prio_speed", "1")
		}
		cmd := exec.CommandContext(ctx, cfg.FFmpeg, append(args, "-f", format, "pipe:1")...)
		cmd.Env = videoEnvironment()
		data, e := cmd.Output()
		if e != nil || len(data) == 0 {
			return fmt.Errorf("%s hardware probe failed for %s", cfg.Accelerator, format)
		}
		if cfg.NativeVT {
			// Validate both actual direct conversion paths before advertising
			// this worker. FFmpeg alone tests neither the callback nor RTP.
			target, targetProfile := hevcCodec, ""
			if out == hevcCodec {
				target, targetProfile = avcCodec, "baseline"
			}
			v := newVideoEncoder("", out, target, targetProfile, nil)
			finished := errors.New("probe complete")
			err := v.nativeVideo(ctx, accessUnit{payload: data}, func(p *rtp.Packet) error {
				if p.Marker {
					return finished
				}
				return nil
			})
			if !errors.Is(err, finished) {
				return fmt.Errorf("native VideoToolbox probe for %s: %w", format, err)
			}
		}
		if cfg.HWDecode {
			if cfg.HardwareScale169 {
				check := exec.CommandContext(ctx, cfg.FFmpeg, "-v", "error", "-nostdin", "-hwaccel", "videotoolbox", "-hwaccel_output_format", "videotoolbox_vld", "-f", format, "-i", "pipe:0", "-vf", "scale_vt=w=1280:h=720,setsar=1", "-c:v", name+"_videotoolbox", "-allow_sw", "0", "-frames:v", "1", "-f", "null", "-")
				check.Env = videoEnvironment()
				check.Stdin = bytes.NewReader(data)
				if err := check.Run(); err != nil {
					return fmt.Errorf("VideoToolbox scaling probe failed for %s", format)
				}
			}
			device := cfg.Accelerator
			if device == "nvenc" {
				device = "cuda"
			}
			cmd = exec.CommandContext(ctx, cfg.FFmpeg, "-v", "error", "-nostdin", "-hwaccel", device, "-f", format, "-i", "pipe:0", "-frames:v", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
			cmd.Env = videoEnvironment()
			cmd.Stdin = bytes.NewReader(data)
			frame, e := cmd.Output()
			if e != nil || len(frame) != 1280*720*3/2 {
				return fmt.Errorf("%s hardware decode failed for %s", cfg.Accelerator, format)
			}
		}
	}
	return nil
}

func videoEnvironment() []string { return []string{"LANG=C", "PATH=/usr/bin:/bin"} }

func RunTranscoder(ctx context.Context, path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	raw, e := io.ReadAll(io.LimitReader(f, 65537))
	f.Close()
	var cfg WorkerConfig
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if e != nil || len(raw) > 65536 || dec.Decode(&cfg) != nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("invalid transcoder JSON configuration")
	}
	if e = cfg.validate(); e != nil {
		return e
	}
	tlsConfig, e := cfg.TLS.config(true)
	if e != nil {
		return e
	}
	if e = cfg.probe(ctx); e != nil {
		return e
	}
	ln, e := net.Listen("tcp4", cfg.Listen)
	if e != nil {
		return e
	}
	log.Printf("video worker ready on %s, streams=%d accelerator=%s hardware_decode=%t native_vt=%t", ln.Addr(), cfg.Streams, cfg.Accelerator, cfg.HWDecode, cfg.NativeVT)
	return cfg.serve(ctx, ln, tlsConfig)
}

func (cfg WorkerConfig) serve(parent context.Context, ln net.Listener, config *tls.Config) error {
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer func() { cancel(); stop(); ln.Close(); wg.Wait() }()
	clients := make(chan struct{}, cfg.Streams+16)
	work := make(chan struct{}, cfg.Streams)
	for {
		raw, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case clients <- struct{}{}:
		default:
			raw.Close()
			continue
		}
		wg.Go(func() {
			defer func() { <-clients; raw.Close() }()
			stop := context.AfterFunc(ctx, func() { raw.Close() })
			defer stop()
			c := tls.Server(raw, config)
			_ = raw.SetDeadline(time.Now().Add(setupTimeout))
			if c.HandshakeContext(ctx) != nil {
				return
			}
			state := c.ConnectionState()
			if (state.NegotiatedProtocol != workerProtocol && state.NegotiatedProtocol != adaptiveProtocol) || len(state.PeerCertificates) == 0 || state.PeerCertificates[0].VerifyHostname(cfg.GatewayName) != nil {
				return
			}
			var hello [4]byte
			if _, err := io.ReadFull(c, hello[:]); err != nil || hello[0] != 'T' || hello[1] != 1 || int(hello[2]) >= len(conversions) || hello[3] > 1 {
				return
			}
			job := conversions[hello[2]]
			if !accepts(cfg.Direction, job.output != vp8Codec) {
				_, _ = c.Write([]byte{0})
				return
			}
			select {
			case work <- struct{}{}:
				defer func() { <-work }()
			default:
				_, _ = c.Write([]byte{0})
				return
			}
			if _, err := c.Write([]byte{1}); err != nil {
				return
			}
			_ = c.SetDeadline(time.Time{})
			v := newVideoEncoder(cfg.FFmpeg, job.input, job.output, job.profile, nil)
			v.hd = hello[3] == 1
			v.accelerator = cfg.Accelerator
			v.hwDecode = cfg.HWDecode
			v.scaleVT = cfg.HardwareScale169
			v.nativeVT = cfg.NativeVT
			v.sharedHost = cfg.SharedHost
			cfg.process(ctx, c, v, state.NegotiatedProtocol == adaptiveProtocol && v.hd)
		})
	}
}

func (cfg WorkerConfig) process(parent context.Context, c net.Conn, v *videoEncoder, adaptive bool) {
	v.quality.capable.Store(adaptive)
	ctx, cancel := context.WithCancel(parent)
	var writeMu sync.Mutex
	send := func(data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = c.SetWriteDeadline(time.Now().Add(setupTimeout))
		_, err := c.Write(data)
		return err
	}
	var wg sync.WaitGroup
	defer func() { cancel(); c.Close(); wg.Wait() }()
	wg.Go(func() {
		defer cancel()
		var header [8]byte
		var previous videoLevel
		for {
			_ = c.SetReadDeadline(time.Now().Add(idleTimeout))
			if _, err := io.ReadFull(c, header[:]); err != nil {
				return
			}
			n, level, err := decodeJobHeader(header, adaptive)
			if err != nil {
				return
			}
			if n == 0 {
				if send([]byte{0, 0}) != nil {
					return
				}
				continue
			}
			u := accessUnit{timestamp: binary.BigEndian.Uint32(header[4:]), payload: make([]byte, n), level: level}
			if _, err := io.ReadFull(c, u.payload); err != nil {
				return
			}
			if level != previous && !v.isKey(u) {
				return
			}
			previous = level
			select {
			case v.queue <- u:
			case <-ctx.Done():
				return
			}
		}
	})
	// A receive-only heartbeat would time out on continuously sending cameras
	// with no encoded output. That failure should trigger reassignment.
	var b [1538]byte
	err := v.run(ctx, func(p *rtp.Packet) error {
		n, err := p.MarshalTo(b[2:])
		if err != nil {
			return err
		}
		binary.BigEndian.PutUint16(b[:2], uint16(n))
		return send(b[:n+2])
	})
	if ctx.Err() == nil && err != nil && !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
		log.Printf("video worker %s to %s stopped: %v", v.input, v.output, err)
	}
}
