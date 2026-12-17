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
	"runtime"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

const maxVideoBytes = 2 << 20

type accessUnit struct {
	level     videoLevel
	timestamp uint32
	payload   []byte
}

type relayPressure struct {
	bursts, timeouts atomic.Uint64
}

// One producer per stream. Reads are serialized in cameraOutput for the
// switched direction. An overloaded encoder drops whole frames, never stalls
// WebRTC, audio or signaling. FFmpeg starts only after the first frame.
type videoEncoder struct {
	quality                            streamBudget
	level                              videoLevel
	sharedHost                         bool
	priority                           *mediaPriority
	relay                              atomic.Pointer[relayPressure]
	pool                               *videoPool
	hd                                 bool
	accelerator                        string
	hwDecode, scaleVT, nativeVT        bool
	executable, input, output, profile string
	parameterSets                      []byte
	queue                              chan accessUnit
	unit                               accessUnit
	avc                                codecs.H264Packet
	avcFragment                        byte
	hevcFragment                       uint16
	last                               uint16
	source                             uint32
	packets, bytes                     int
	discard, waitForKey                bool
}

func newVideoEncoder(executable, input, output, profile string, parameters []byte) *videoEncoder {
	return &videoEncoder{executable: executable, input: input, output: output, profile: profile, parameterSets: parameters, queue: make(chan accessUnit, 6)}
}

func (v *videoEncoder) push(p *rtp.Packet) bool {
	if p.Timestamp != v.unit.timestamp || v.source != p.SSRC || v.packets == 0 {
		v.unit = accessUnit{timestamp: p.Timestamp}
		v.source = p.SSRC
		v.packets, v.bytes, v.discard = 0, 0, false
		v.avc = codecs.H264Packet{}
		v.avcFragment = 0
		v.hevcFragment = 0
	}
	if v.discard {
		return false
	}
	if v.packets > 0 && p.SequenceNumber != v.last+1 {
		v.discard = true
		return false
	}
	v.packets++
	v.last = p.SequenceNumber
	v.bytes += len(p.Payload)
	if len(p.Payload) == 0 || v.packets > 2048 || v.bytes > maxVideoBytes {
		v.discard = true
		return false
	}
	var raw []byte
	var err error
	switch v.input {
	case avcCodec:
		// Avoid the depacketizer's intermediate allocation for single
		// NALs. Never accept a missing FU start/end as a complete picture.
		kind := p.Payload[0] & 31
		if p.Payload[0]&0x80 != 0 || kind != 28 && v.avcFragment != 0 {
			v.discard = true
			return false
		}
		if kind > 0 && kind < 24 {
			v.unit.payload = append(v.unit.payload, 0, 0, 0, 1)
			raw = p.Payload
		} else {
			if kind == 28 && !v.avcFU(p) {
				v.discard = true
				return false
			}
			raw, err = v.avc.Unmarshal(p.Payload)
		}
	case hevcCodec:
		if !v.appendHEVC(p) {
			v.discard = true
			return false
		}
	case vp8Codec:
		var c codecs.VP8Packet
		raw, err = c.Unmarshal(p.Payload)
		if v.packets == 1 && (c.S != 1 || c.PID != 0) {
			v.discard = true
			return false
		}
	default:
		return false
	}
	if err != nil || len(v.unit.payload)+len(raw) > maxVideoBytes {
		v.discard = true
		return false
	}
	v.unit.payload = append(v.unit.payload, raw...)
	if !p.Marker {
		return false
	}
	complete := len(v.unit.payload) > 0
	if complete {
		v.enqueue(v.unit)
	}
	v.packets = 0
	v.unit.payload = nil
	return complete
}

// Only the RTP reader enqueues frames. After overload the prediction
// chain is broken. Start at the next keyframe, dropping stale work even
// if the encoder already freed some space while we awaited that key.
func (v *videoEncoder) enqueue(u accessUnit) {
	if !v.waitForKey {
		select {
		case v.queue <- u:
			return
		default:
			// A burst after a scheduling pause can fill the short queue
			// before the relay gets a turn. Allow a quarter of a frame
			// for it to drain. Never delay an FFmpeg, audio or SFU reader.
			if stats := v.relay.Load(); stats != nil {
				stats.bursts.Add(1)
				timer := time.NewTimer(time.Second / 120)
				select {
				case v.queue <- u:
					timer.Stop()
					return
				case <-timer.C:
					stats.timeouts.Add(1)
				}
			}
			v.congested(time.Now())
			v.waitForKey = true
		}
	}
	if !v.isKey(u) {
		return
	}
	for {
		select {
		case <-v.queue:
		default:
			v.waitForKey = false
			v.queue <- u
			return
		}
	}
}

func (v *videoEncoder) args(port int, ssrc uint32) []string {
	dims, fps, bitrate, peak := "640:360", "15", "260k", "300k"
	if v.hd {
		spec := hdLevels[v.level]
		dims, fps, bitrate, peak = spec.size, "30", spec.bitrate, spec.peak
	}
	a := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-max_alloc", "67108864", "-protocol_whitelist", "pipe", "-threads", "1", "-filter_threads", "1", "-max_pixels", "8294400", "-flags", "+low_delay", "-analyzeduration", "1", "-probesize", "32", "-fpsprobesize", "0"}
	// Keep the GPU surface between decode and encode on dedicated 16:9
	// terminals. Ordinary cameras still use aspect-preserving padding.
	scaleVT := v.scaleVT && v.hwDecode && v.accelerator == "videotoolbox" && v.hd && v.input != vp8Codec && v.output != vp8Codec
	if v.hwDecode && v.input != vp8Codec {
		device := v.accelerator
		if device == "nvenc" {
			device = "cuda"
		}
		a = append(a, "-hwaccel", device)
		if scaleVT {
			a = append(a, "-hwaccel_output_format", "videotoolbox_vld")
		}
	}
	switch v.input {
	case vp8Codec:
		a = append(a, "-f", "ivf")
	case avcCodec:
		a = append(a, "-f", "h264", "-framerate", fps, "-raw_packet_size", "256")
	case hevcCodec:
		a = append(a, "-f", "hevc", "-framerate", fps, "-raw_packet_size", "256")
	}
	if !v.hd && v.input != vp8Codec {
		a = append(a, "-use_wallclock_as_timestamps", "1")
	}
	// Bound decoder/encoder usage per active call. Never pass SDP strings as
	// options or URLs. A separate local RTP socket preserves packet boundaries.
	filter := "scale=" + dims + ":force_original_aspect_ratio=decrease:force_divisible_by=2,pad=" + dims + ":(ow-iw)/2:(oh-ih)/2,setsar=1,format=yuv420p"
	if scaleVT {
		filter = "scale_vt=w=" + hdLevels[v.level].w + ":h=" + hdLevels[v.level].h + ",setsar=1"
	}
	a = append(a, "-i", "pipe:0", "-map", "0:v:0", "-an", "-sn", "-dn", "-vf", filter)
	mode := "vfr"
	speed := "8"
	if v.hd {
		// With jittery input vfr silently discards frames in the same 1/30 s bin.
		mode = "passthrough"
		speed = "16"
	}
	switch {
	case v.output == vp8Codec:
		a = append(a, "-c:v", "libvpx", "-deadline", "realtime", "-cpu-used", speed, "-lag-in-frames", "0", "-auto-alt-ref", "0")
		if v.hd {
			a = append(a, "-static-thresh", "100", "-qmin", "10")
		}
	case v.accelerator == "videotoolbox" || v.accelerator == "nvenc":
		codec, profile := "h264", v.profile
		if v.output == hevcCodec {
			codec, profile = "hevc", "main"
		}
		a = append(a, "-c:v", codec+"_"+v.accelerator, "-profile:v", profile)
		if v.accelerator == "videotoolbox" {
			a = append(a, "-allow_sw", "0", "-realtime", "1", "-prio_speed", "1")
			if v.output == avcCodec {
				a = append(a, "-level:v", "3.1")
			}
		} else {
			a = append(a, "-level:v", "3.1", "-preset", "p1", "-tune", "ull", "-rc-lookahead", "0", "-zerolatency", "1", "-rc", "cbr")
		}
	case v.output == avcCodec:
		preset := "veryfast"
		if v.hd && v.profile == "baseline" {
			preset = "ultrafast"
		}
		a = append(a, "-c:v", "libx264", "-preset", preset, "-tune", "zerolatency", "-profile:v", v.profile, "-level:v", "3.1", "-x264-params", "repeat-headers=1:scenecut=0")
	case v.output == hevcCodec:
		a = append(a, "-c:v", "libx265", "-preset", "ultrafast", "-tune", "zerolatency", "-profile:v", "main", "-x265-params", "level-idc=3.1:repeat-headers=1:pools=none:frame-threads=1:log-level=error")
	}
	a = append(a, "-threads", "1", "-g", fps, "-bf", "0", "-b:v", bitrate, "-maxrate", peak, "-bufsize", peak, "-fps_mode", mode, "-enc_time_base", "1:30")
	if port == 0 && v.hd && v.output != vp8Codec {
		format := "h264"
		if v.output == hevcCodec {
			format = "hevc"
		}
		for i, arg := range a {
			if arg == "-x264-params" || arg == "-x265-params" {
				a[i+1] += ":aud=1"
			}
		}
		return append(a, "-f", format, "-flush_packets", "1", "pipe:1")
	}
	return append(a, "-f", "rtp", "-payload_type", "96", "-rtpflags", "skip_rtcp", "-ssrc", strconv.FormatUint(uint64(ssrc), 10), "-flush_packets", "1", fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1180&localrtcpport=0&rtcpport=%d", port, port))
}

func isVP8Key(b []byte) bool {
	return len(b) >= 10 && b[0]&1 == 0 && bytes.Equal(b[3:6], []byte{0x9d, 1, 0x2a})
}

func (v *videoEncoder) feed(ctx context.Context, w io.WriteCloser, frame accessUnit, timeline chan<- uint32, next chan<- accessUnit) {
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
	// Preserve in-band parameter sets for terminals which only supply
	// SPS/PPS (or VPS) at the start of the call.
	var avc avcHeaders
	var hevc hevcHeaders
	prepare := func(u accessUnit) accessUnit {
		switch v.input {
		case avcCodec:
			return avc.withParameters(u)
		case hevcCodec:
			return hevc.withParameters(u)
		}
		return u
	}
	if v.hd {
		prepare(frame)
	}
	last := frame.timestamp
	var ticks, number uint64
	for {
		if v.hd {
			select {
			case timeline <- frame.timestamp:
			default:
				// A faulty child must not keep the feeder blocked forever.
				select {
				case timeline <- frame.timestamp:
				case <-ctx.Done():
					return
				case <-time.After(setupTimeout):
					return
				}
			}
		}
		if v.input == vp8Codec {
			var header [12]byte
			ticks += uint64(frame.timestamp - last)
			last = frame.timestamp
			binary.LittleEndian.PutUint32(header[:], uint32(len(frame.payload)))
			pts := (ticks + 1500) / 3000
			if v.hd {
				pts = number
				number++
			}
			binary.LittleEndian.PutUint64(header[4:], pts)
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
		if v.hd && v.isKey(frame) {
			if v.priority != nil {
				frame.level = v.keyBudget(time.Now())
			}
			prepared := prepare(frame)
			if frame.level != v.level {
				// Stop feeding at the IDR and let FFmpeg flush its tail.
				next <- prepared
				return
			}
		}
	}
}

func (v *videoEncoder) isKey(u accessUnit) bool {
	if v.input == vp8Codec {
		return isVP8Key(u.payload)
	}
	// Annex B IDR (AVC) or random access picture (HEVC).
	data := u.payload
	for len(data) > 3 {
		i := bytes.Index(data, []byte{0, 0, 1})
		if i < 0 || i+3 >= len(data) {
			break
		}
		data = data[i+3:]
		h := data[0]
		nal := (h >> 1) & 63
		if v.input == avcCodec && h&31 == 5 || v.input == hevcCodec && nal >= 16 && nal <= 21 {
			return true
		}
	}
	return false
}

func (v *videoEncoder) nextKey(ctx context.Context) (accessUnit, error) {
	for {
		select {
		case <-ctx.Done():
			return accessUnit{}, ctx.Err()
		case u := <-v.queue:
			if v.isKey(u) {
				return u, nil
			}
		}
	}
}

func (v *videoEncoder) run(parent context.Context, deliver func(*rtp.Packet) error) error {
	first, err := v.nextKey(parent)
	if err != nil {
		return err
	}
	return v.runFrom(parent, first, deliver)
}

func (v *videoEncoder) attempt(parent context.Context, first accessUnit, deliver func(*rtp.Packet) error, resume bool) error {
	if v.pool != nil {
		return v.distributed(parent, first, deliver, resume)
	}
	return v.local(parent, first, deliver)
}

func (v *videoEncoder) local(parent context.Context, first accessUnit, deliver func(*rtp.Packet) error) error {
	if v.nativeVT && v.hd && (v.input == avcCodec && v.output == hevcCodec || v.input == hevcCodec && v.output == avcCodec && v.profile == "baseline") {
		return v.nativeVideo(parent, first, deliver)
	}
	if v.priority != nil && v.hd {
		v.quality.capable.Store(true)
		first.level = v.keyBudget(time.Now())
	}
	for parent.Err() == nil {
		next := make(chan accessUnit, 1)
		v.level = first.level
		if err := v.encodeLevel(parent, first, deliver, next); err != nil {
			return err
		}
		first = <-next
	}
	return parent.Err()
}

// One FFmpeg process per segment. The same worker reservation, mTLS
// connection and RTP timestamp checks span all quality changes.
func (v *videoEncoder) encodeLevel(parent context.Context, first accessUnit, deliver func(*rtp.Packet) error, next chan accessUnit) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var conn *net.UDPConn
	var err error
	port := 0
	pipe := v.hd && v.input != vp8Codec && v.output != vp8Codec && (v.accelerator == "" || v.accelerator == "cpu")
	if !pipe {
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return err
		}
		defer conn.Close()
		_ = conn.SetReadBuffer(1 << 20)
		port = conn.LocalAddr().(*net.UDPAddr).Port
	}
	var rnd [4]byte
	rand.Read(rnd[:])
	ssrc := binary.BigEndian.Uint32(rnd[:])&0x7fffffff | 1
	exe, args := v.executable, v.args(port, ssrc)
	// Cover both gateway-local FFmpeg and macOS VideoToolbox workers.
	// On Linux the standalone worker service already runs with Nice=5.
	if runtime.GOOS == "darwin" {
		exe, args = "/usr/bin/nice", append([]string{"-n", "5", exe}, args...)
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	// The child has no access to tokens passed in environment variables.
	cmd.Env = videoEnvironment()
	cmd.WaitDelay = time.Second
	if pipe {
		return v.softwarePictures(ctx, cancel, cmd, first, deliver, next, ssrc)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	err = v.startEncoder(cmd)
	if err != nil {
		in.Close()
		return errors.New("video transcoder failed to start")
	}
	var processErr error
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		processErr = cmd.Wait()
		cancel()
		if len(next) != 0 {
			// A flushed UDP tail can still be queued after the process
			// exits. Never acknowledge a cutover with a missing marker.
			_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		} else {
			conn.Close()
		}
	}()
	timeline := make(chan uint32, 24)
	fed := make(chan struct{})
	go func() { defer close(fed); v.feed(ctx, in, first, timeline, next) }()
	defer func() { cancel(); <-stopped; <-fed }()
	var stamp uint32
	var started, received bool
	var lastSeq uint16
	var wire [1536]byte
	for {
		n, addr, e := conn.ReadFromUDP(wire[:])
		if e != nil {
			if parent.Err() != nil {
				return parent.Err()
			}
			if len(next) != 0 && !started && len(timeline) == 0 {
				return nil
			}
			select {
			case <-stopped:
				if processErr != nil {
					return fmt.Errorf("video transcoder stopped: %w", processErr)
				}
			default:
			}
			if len(next) != 0 {
				return errors.New("video encoder cutover missed final RTP marker")
			}
			return errors.New("video transcoder stopped")
		}
		var packet rtp.Packet
		if !addr.IP.IsLoopback() || packet.Unmarshal(wire[:n]) != nil || packet.Version != 2 || packet.SSRC != ssrc || packet.PayloadType != 96 || len(packet.Payload) == 0 || len(packet.Payload) > 1400 {
			continue
		}
		// Never hide a dropped UDP fragment when assigning a stable
		// sequence to the remote stream. Restart on a complete keyframe.
		if received && packet.SequenceNumber != lastSeq+1 {
			return errors.New("local encoder RTP discontinuity")
		}
		received, lastSeq = true, packet.SequenceNumber
		// The HD profile disables B frames and frame duplication. Use the
		// source RTP timeline across the codec boundary and preserve gaps.
		if v.hd {
			if !started {
				select {
				case stamp = <-timeline:
				default:
					return errors.New("unexpected encoder frame")
				}
			}
			packet.Timestamp = stamp
			started = !packet.Marker
		}
		if err := deliver(&packet); err != nil {
			return err
		}
		if v.hd && packet.Marker {
			if v.priority != nil {
				v.priority.budget.frames[v.level].Add(1)
			}
			if len(next) != 0 && len(timeline) == 0 {
				return nil
			}
		}
	}
}
