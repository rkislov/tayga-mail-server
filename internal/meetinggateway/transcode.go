// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

const maxVideoBytes = 2 << 20

type accessUnit struct {
	timestamp uint32
	payload   []byte
}

// One producer per stream. Reads are serialized in cameraOutput for the
// switched direction. An overloaded encoder drops whole frames, never stalls
// WebRTC, audio or signaling. FFmpeg starts only after the first frame.
type videoEncoder struct {
	executable, input, output, profile string
	parameterSets                      []byte
	queue                              chan accessUnit
	unit                               accessUnit
	avc                                codecs.H264Packet
	hevc                               codecs.H265Depacketizer
	last                               uint16
	source                             uint32
	packets, bytes                     int
	discard                            bool
}

func newVideoEncoder(executable, input, output, profile string, parameters []byte) *videoEncoder {
	return &videoEncoder{executable: executable, input: input, output: output, profile: profile, parameterSets: parameters, queue: make(chan accessUnit, 3)}
}

func (v *videoEncoder) push(p *rtp.Packet) {
	if p.Timestamp != v.unit.timestamp || v.source != p.SSRC || v.packets == 0 {
		v.unit = accessUnit{timestamp: p.Timestamp}
		v.source = p.SSRC
		v.packets, v.bytes, v.discard = 0, 0, false
		v.avc = codecs.H264Packet{}
		v.hevc = codecs.H265Depacketizer{}
	}
	if v.discard {
		return
	}
	if v.packets > 0 && p.SequenceNumber != v.last+1 {
		v.discard = true
		return
	}
	v.packets++
	v.last = p.SequenceNumber
	v.bytes += len(p.Payload)
	if len(p.Payload) == 0 || v.packets > 2048 || v.bytes > maxVideoBytes {
		v.discard = true
		return
	}
	var raw []byte
	var err error
	switch v.input {
	case avcCodec:
		if v.packets == 1 && !v.avc.IsPartitionHead(p.Payload) {
			v.discard = true
			return
		}
		raw, err = v.avc.Unmarshal(p.Payload)
	case hevcCodec:
		if v.packets == 1 && !v.hevc.IsPartitionHead(p.Payload) {
			v.discard = true
			return
		}
		// The HEVC depacketizer retains slices while joining FU fragments.
		raw, err = v.hevc.Unmarshal(bytes.Clone(p.Payload))
	case vp8Codec:
		var c codecs.VP8Packet
		raw, err = c.Unmarshal(p.Payload)
		if v.packets == 1 && (c.S != 1 || c.PID != 0) {
			v.discard = true
			return
		}
	default:
		return
	}
	if err != nil || len(v.unit.payload)+len(raw) > maxVideoBytes {
		v.discard = true
		return
	}
	v.unit.payload = append(v.unit.payload, raw...)
	if !p.Marker {
		return
	}
	if len(v.unit.payload) > 0 {
		select {
		case v.queue <- v.unit:
		default:
		}
	}
	v.packets = 0
	v.unit.payload = nil
}

func (v *videoEncoder) args(port int, ssrc uint32) []string {
	a := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-max_alloc", "67108864", "-protocol_whitelist", "pipe", "-threads", "1", "-filter_threads", "1", "-max_pixels", "8294400", "-flags", "+low_delay", "-analyzeduration", "1", "-probesize", "32", "-fpsprobesize", "0"}
	switch v.input {
	case vp8Codec:
		a = append(a, "-f", "ivf")
	case avcCodec:
		a = append(a, "-f", "h264", "-framerate", "15", "-use_wallclock_as_timestamps", "1")
	case hevcCodec:
		a = append(a, "-f", "hevc", "-framerate", "15", "-use_wallclock_as_timestamps", "1")
	}
	// Bound decoder/encoder usage per active call. Never pass SDP strings as
	// options or URLs. A separate local RTP socket preserves packet boundaries.
	a = append(a, "-i", "pipe:0", "-map", "0:v:0", "-an", "-sn", "-dn", "-vf", "scale=640:360:force_original_aspect_ratio=decrease:force_divisible_by=2,pad=640:360:(ow-iw)/2:(oh-ih)/2,setsar=1,format=yuv420p")
	switch v.output {
	case vp8Codec:
		a = append(a, "-c:v", "libvpx", "-deadline", "realtime", "-cpu-used", "8", "-lag-in-frames", "0", "-auto-alt-ref", "0")
	case avcCodec:
		a = append(a, "-c:v", "libx264", "-preset", "veryfast", "-tune", "zerolatency", "-profile:v", v.profile, "-level:v", "3.1", "-x264-params", "repeat-headers=1:scenecut=0")
	case hevcCodec:
		a = append(a, "-c:v", "libx265", "-preset", "ultrafast", "-tune", "zerolatency", "-profile:v", "main", "-x265-params", "level-idc=3.1:repeat-headers=1:pools=none:frame-threads=1:log-level=error")
	}
	return append(a, "-threads", "1", "-g", "15", "-bf", "0", "-b:v", "260k", "-maxrate", "300k", "-bufsize", "300k", "-fps_mode", "vfr", "-enc_time_base", "1:30", "-f", "rtp", "-payload_type", "96", "-rtpflags", "skip_rtcp", "-ssrc", strconv.FormatUint(uint64(ssrc), 10), "-flush_packets", "1", fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1180&rtcpport=%d", port, port))
}

func isVP8Key(b []byte) bool {
	return len(b) >= 10 && b[0]&1 == 0 && bytes.Equal(b[3:6], []byte{0x9d, 1, 0x2a})
}

func (v *videoEncoder) feed(ctx context.Context, w io.WriteCloser, frame accessUnit) {
	defer w.Close()
	if v.input == vp8Codec {
		b := frame.payload
		if !isVP8Key(b) {
			return
		}
		var ivf [32]byte
		copy(ivf[:], "DKIF")
		ivf[6] = 32
		copy(ivf[8:], "VP80")
		copy(ivf[12:16], b[6:10])
		// IVF declares a nominal frame rate. A 90 kHz RTP clock here would
		// cause the H.26x encoders to attempt 90,000 fps and exceed level 3.1.
		binary.LittleEndian.PutUint32(ivf[16:], 30)
		binary.LittleEndian.PutUint32(ivf[20:], 1)
		if _, err := w.Write(ivf[:]); err != nil {
			return
		}
	} else if len(v.parameterSets) > 0 {
		if _, err := w.Write(v.parameterSets); err != nil {
			return
		}
	}
	last := frame.timestamp
	var ticks uint64
	for {
		if v.input == vp8Codec {
			var header [12]byte
			ticks += uint64(frame.timestamp - last)
			last = frame.timestamp
			binary.LittleEndian.PutUint32(header[:], uint32(len(frame.payload)))
			binary.LittleEndian.PutUint64(header[4:], (ticks+1500)/3000)
			if _, err := w.Write(header[:]); err != nil {
				return
			}
		}
		if _, err := w.Write(frame.payload); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case frame = <-v.queue:
		}
	}
}

func (v *videoEncoder) run(parent context.Context, deliver func(*rtp.Packet) error) error {
	var first accessUnit
	for {
		select {
		case <-parent.Done():
			return parent.Err()
		case first = <-v.queue:
		}
		// The initial keyframe may have been lost. Wait for another one
		// instead of closing the call on an undecodable delta frame.
		if v.input != vp8Codec || isVP8Key(first.payload) {
			break
		}
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return err
	}
	defer conn.Close()
	var rnd [4]byte
	rand.Read(rnd[:])
	ssrc := binary.BigEndian.Uint32(rnd[:])&0x7fffffff | 1
	cmd := exec.CommandContext(ctx, v.executable, v.args(conn.LocalAddr().(*net.UDPAddr).Port, ssrc)...)
	// The child has no access to tokens passed in environment variables.
	cmd.Env = []string{"LANG=C", "PATH=/usr/bin:/bin"}
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		in.Close()
		return errors.New("video transcoder failed to start")
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = cmd.Wait()
		cancel()
		conn.Close()
	}()
	go v.feed(ctx, in, first)
	defer func() { cancel(); <-stopped }()
	var wire [1536]byte
	for {
		n, addr, e := conn.ReadFromUDP(wire[:])
		if e != nil {
			if parent.Err() != nil {
				return parent.Err()
			}
			return errors.New("video transcoder stopped")
		}
		var packet rtp.Packet
		if !addr.IP.IsLoopback() || packet.Unmarshal(wire[:n]) != nil || packet.Version != 2 || packet.SSRC != ssrc || packet.PayloadType != 96 || len(packet.Payload) == 0 || len(packet.Payload) > 1400 {
			continue
		}
		if err := deliver(&packet); err != nil {
			return err
		}
	}
}
