// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	codec "github.com/pion/opus"
	"github.com/pion/rtp/codecs"
)

const maxRecordSources = 500
const maxRecordFrame = 4 << 20

type recordAudio struct {
	name              string
	previousArrival   int64
	previousTimestamp uint32
	file              *os.File
	decode            *codec.Decoder
	last              uint16
	version           uint64
	base              uint32
	origin, samples   int64
	pcm               [5760]int16
	bytes             [11520]byte
}

func (a *recordAudio) write(f recordFrame) error {
	at := f.at.Microseconds() * 48 / 1000
	if a.decode == nil || a.version != f.version {
		dec, err := codec.NewDecoderWithOutput(48000, 1)
		if err != nil {
			return err
		}
		a.decode = &dec
		a.version = f.version
		a.base = f.timestamp
		a.origin = at
	} else if int16(f.seq-a.last) <= 0 {
		return nil
	}
	a.last = f.seq
	n, err := a.decode.DecodeToInt16(f.payload, a.pcm[:])
	if err != nil || n < 1 {
		return nil
	}
	start := a.origin + int64(uint32(f.timestamp-a.base))
	// The RTP clock is authoritative within a talkspurt. A track restart
	// or a clock discontinuity is anchored to the room's monotonic clock.
	// Do not insert half a second of silence when scheduling jitter
	// accumulates across an otherwise continuous stream. A real pause or
	// a discontinuous media clock still needs to resynchronise with video.
	elapsed := at - a.previousArrival
	delta := int64(int32(f.timestamp - a.previousTimestamp))
	a.previousArrival, a.previousTimestamp = at, f.timestamp
	if start > at+24000 || start < at-24000 && (elapsed-delta > 12000 || delta <= 0) {
		a.origin, a.base, start = at, f.timestamp, at
	}
	start = max(start, a.samples)
	if start > at+48000 {
		return nil
	}
	for i, s := range a.pcm[:n] {
		binary.LittleEndian.PutUint16(a.bytes[i*2:], uint16(s))
	}
	_, err = a.file.WriteAt(a.bytes[:n*2], 44+start*2)
	a.samples = start + int64(n)
	return err
}

func wavHeader(samples int64) [44]byte {
	var h [44]byte
	copy(h[:], "RIFF")
	binary.LittleEndian.PutUint32(h[4:], uint32(samples*2+36))
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1)
	binary.LittleEndian.PutUint16(h[22:], 1)
	binary.LittleEndian.PutUint32(h[24:], 48000)
	binary.LittleEndian.PutUint32(h[28:], 96000)
	binary.LittleEndian.PutUint16(h[32:], 2)
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], uint32(samples*2))
	return h
}

func completeWAV(file *os.File, samples int64) error {
	h := wavHeader(samples)
	if _, err := file.WriteAt(h[:], 0); err != nil {
		return err
	}
	return file.Truncate(44 + samples*2)
}

type recordVideo struct {
	file         *os.File
	name         string
	first, last  time.Duration
	frames       uint32
	bytesWritten int64
}

func (v *recordVideo) append(path string, data []byte, at time.Duration) error {
	if v.file == nil {
		if len(data) < 10 || data[0]&1 != 0 {
			return nil
		}
		file, err := os.OpenFile(filepath.Join(path, v.name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		v.first, v.file = at, file
		var h [32]byte
		copy(h[:], "DKIF")
		binary.LittleEndian.PutUint16(h[6:], 32)
		copy(h[8:], "VP80")
		copy(h[12:16], data[6:10])
		binary.LittleEndian.PutUint32(h[16:], 1000)
		binary.LittleEndian.PutUint32(h[20:], 1)
		if _, err = file.Write(h[:]); err != nil {
			return err
		}
	}
	var h [12]byte
	binary.LittleEndian.PutUint32(h[:], uint32(len(data)))
	at = max(at, v.last+time.Millisecond)
	binary.LittleEndian.PutUint64(h[4:], uint64((at - v.first).Milliseconds()))
	if _, err := v.file.Write(h[:]); err != nil {
		return err
	}
	if _, err := v.file.Write(data); err != nil {
		return err
	}
	if v.frames == 0 {
		v.bytesWritten = 32
	}
	v.bytesWritten += int64(len(h) + len(data))
	v.frames++
	v.last = at
	return nil
}

type videoAssembler struct {
	version           uint64
	seq               uint16
	timestamp         uint32
	ready, assembling bool
	buf               []byte
}

// Do not feed partial interframes to the recording decoder. Resume at
// a verified VP8 keyframe after a lost packet or a new publisher version.
func (a *videoAssembler) frame(f recordFrame) ([]byte, bool) {
	var vp codecs.VP8Packet
	data, err := vp.Unmarshal(f.payload)
	if err != nil || len(data) == 0 {
		return nil, false
	}
	if a.version != f.version || f.seq != a.seq+1 {
		a.ready, a.assembling = false, false
	}
	a.version, a.seq = f.version, f.seq
	if vp.S == 1 && vp.PID == 0 {
		if a.assembling {
			a.ready = false
		}
		a.timestamp, a.assembling, a.buf = f.timestamp, true, a.buf[:0]
	}
	if !a.assembling || a.timestamp != f.timestamp || len(a.buf)+len(data) > maxRecordFrame {
		a.assembling, a.ready = false, false
		return nil, false
	}
	a.buf = append(a.buf, data...)
	if !f.marker {
		return nil, false
	}
	a.assembling = false
	key := a.buf[0]&1 == 0
	if key {
		a.ready = len(a.buf) >= 10 && string(a.buf[3:6]) == "\x9d\x01\x2a"
		if a.ready {
			w, h := binary.LittleEndian.Uint16(a.buf[6:])&0x3fff, binary.LittleEndian.Uint16(a.buf[8:])&0x3fff
			a.ready = w > 0 && h > 0 && int(w)*int(h) <= 3840*2160
		}
	}
	if !a.ready {
		return nil, false
	}
	return a.buf, key
}

type archiveWriter struct {
	speechProgress *speechProgress
	transcribed    bool
	job            *recordJob
	room           *conference
	microphones    map[string]*recordAudio
	video          map[string]*recordVideo
	sources        map[string]*videoAssembler
	presenter      string
	lastPresenter  time.Duration
	duration       time.Duration
	rendered       []*recordVideo
	recovered      bool
	compressed     bool
}

func (w *archiveWriter) write(f recordFrame) error {
	if !validID(f.id) {
		return errors.New("invalid source session")
	}
	if f.medium == audioMedia {
		a := w.microphones[f.id]
		if a == nil {
			if len(w.microphones) >= maxRecordSources {
				return errors.New("recording audio capacity")
			}
			file, err := os.OpenFile(filepath.Join(w.job.path, "mic-"+f.id+".wav"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
			if err != nil {
				return err
			}
			a = &recordAudio{file: file, name: f.name}
			w.microphones[f.id] = a
		}
		return a.write(f)
	}
	name := "camera-" + f.id
	if f.medium == screenMedia {
		name = "screen-" + f.id
	}
	assembly := w.sources[name]
	if assembly == nil {
		if len(w.sources) >= maxRecordSources*2 {
			return errors.New("recording video capacity")
		}
		assembly = new(videoAssembler)
		w.sources[name] = assembly
	}
	frame, key := assembly.frame(f)
	if frame == nil {
		if !assembly.ready && f.marker {
			w.room.requestKeyframe(f.slot, f.medium)
		}
		return nil
	}
	if f.medium == cameraMedia && w.job.command.Layout == "speaker" {
		if w.presenter != f.id {
			if w.presenter != "" && f.speaker != f.id && f.at-w.lastPresenter < 2*time.Second {
				return nil
			}
			if !key {
				w.room.requestKeyframe(f.slot, cameraMedia)
				return nil
			}
			w.presenter = f.id
		}
		name = "speaker"
		w.lastPresenter = f.at
	}
	v := w.video[name]
	if v == nil {
		if !key {
			return nil
		}
		v = &recordVideo{name: name + ".ivf"}
		w.video[name] = v
	}
	return v.append(w.job.path, frame, f.at)
}

func (w *archiveWriter) mix() error {
	samples := max(int64(4800), w.duration.Microseconds()*48/1000)
	for _, a := range w.microphones {
		samples = max(samples, a.samples)
	}
	w.duration = time.Duration(samples) * time.Second / 48000
	out, err := os.OpenFile(filepath.Join(w.job.path, "mix.wav"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer out.Close()
	if err = completeWAV(out, samples); err != nil {
		return err
	}
	if len(w.microphones) == 0 {
		return nil
	}
	for _, a := range w.microphones {
		if err = completeWAV(a.file, samples); err != nil {
			return err
		}
	}
	const block = 24000
	var buf [block * 2]byte
	var sum [block]int32
	for from := int64(0); from < samples; from += block {
		n := int(min(samples-from, block))
		clear(sum[:n])
		for _, a := range w.microphones {
			if a.samples <= from {
				continue
			}
			if _, err = a.file.ReadAt(buf[:n*2], 44+from*2); err != nil {
				return err
			}
			for i := range n {
				sum[i] += int32(int16(binary.LittleEndian.Uint16(buf[2*i:])))
			}
		}
		for i, s := range sum[:n] {
			binary.LittleEndian.PutUint16(buf[i*2:], uint16(min(32767, max(-32768, s))))
		}
		if _, err = out.WriteAt(buf[:2*n], 44+2*from); err != nil {
			return err
		}
	}
	return nil
}

func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 3, 64) }

// Render after capture. Only locally created IVF and WAV files are inputs.
// The graph is built entirely from bounded numeric settings and track counts.
func (w *archiveWriter) render(name string, videos []*recordVideo) error {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-filter_complex_threads", "2", "-n"}
	duration := seconds(w.duration)
	width, height := w.job.store.width, w.job.store.height
	var filters, links, positions []string
	if len(videos) == 0 {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("color=c=0x152634:s=%dx%d:r=15:d=%s", width, height, duration))
		filters = append(filters, "[0:v]null[v]")
	} else {
		cols := int(math.Ceil(math.Sqrt(float64(len(videos)))))
		rows := (len(videos) + cols - 1) / cols
		cw, ch := width/cols/2*2, height/rows/2*2
		for i, v := range videos {
			args = append(args, "-threads", "1", "-reinit_filter", "0", "-protocol_whitelist", "file", "-f", "ivf", "-i", v.name)
			filters = append(filters, fmt.Sprintf("[%d:v]scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1,format=yuv420p,setpts=PTS-STARTPTS,tpad=start_duration=%s:stop_mode=clone:stop_duration=%s,fps=15,trim=duration=%s[t%d]", i, cw, ch, cw, ch, seconds(v.first), duration, duration, i))
			links = append(links, fmt.Sprintf("[t%d]", i))
			positions = append(positions, fmt.Sprintf("%d_%d", (i%cols)*cw, (i/cols)*ch))
		}
		if len(videos) == 1 {
			filters = append(filters, "[t0]null[v]")
		} else {
			filters = append(filters, fmt.Sprintf("%sxstack=inputs=%d:layout=%s:fill=black,pad=%d:%d:(ow-iw)/2:(oh-ih)/2[v]", strings.Join(links, ""), len(videos), strings.Join(positions, "|"), width, height))
		}
	}
	tmp := name + ".partial.mp4"
	args = append(args, "-protocol_whitelist", "file", "-f", "wav", "-i", "mix.wav", "-filter_complex", strings.Join(filters, ";"), "-map", "[v]", "-map", fmt.Sprintf("%d:a", max(1, len(videos))), "-c:v", "libx264", "-pix_fmt", "yuv420p", "-threads", "2", "-preset", "veryfast", "-crf", "23", "-maxrate", strconv.Itoa(w.job.store.kbps)+"k", "-bufsize", strconv.Itoa(2*w.job.store.kbps)+"k", "-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart", "-t", duration, tmp)
	ctx, cancel := context.WithTimeout(context.Background(), max(45*time.Second, 2*w.duration))
	defer cancel()
	cmd := exec.CommandContext(ctx, w.job.store.ffmpeg, args...)
	cmd.Dir = w.job.path
	cmd.Env = []string{"LANG=C"}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("render %s: %w", name, err)
	}
	path := filepath.Join(w.job.path, tmp)
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	return os.Rename(path, filepath.Join(w.job.path, name+".mp4"))
}

func (w *archiveWriter) finalize() error {
	if err := w.mix(); err != nil {
		return err
	}
	var cameras, screens []*recordVideo
	for name, v := range w.video {
		if v.frames == 0 {
			return errors.New("empty video track")
		}
		var count [4]byte
		binary.LittleEndian.PutUint32(count[:], v.frames)
		if _, err := v.file.WriteAt(count[:], 24); err != nil {
			return err
		}
		if err := v.file.Close(); err != nil {
			return err
		}
		v.file = nil
		if strings.HasPrefix(name, "screen-") {
			screens = append(screens, v)
		} else {
			cameras = append(cameras, v)
		}
	}
	byStart := func(a, b *recordVideo) int {
		if a.first < b.first {
			return -1
		}
		if a.first > b.first {
			return 1
		}
		return strings.Compare(a.name, b.name)
	}
	slices.SortFunc(cameras, byStart)
	slices.SortFunc(screens, byStart)
	combined := cameras
	if w.job.command.Screen == "combined" {
		combined = append(slices.Clone(screens), cameras...)
	}
	// A composite has at most 100 tiles. Preserve overflow tracks without
	// asking FFmpeg to open an unbounded number of simultaneous decoders.
	var rendered []*recordVideo
	group := func(name string, tracks []*recordVideo) error {
		tracks = tracks[:min(100, len(tracks))]
		if err := w.render(name, tracks); err != nil {
			return err
		}
		rendered = append(rendered, tracks...)
		return nil
	}
	if err := group("conference", combined); err != nil {
		return err
	}
	if w.job.command.Screen == "separate" && len(screens) > 0 {
		if err := group("screen", screens); err != nil {
			return err
		}
	}
	// Keep raw files until the manifest and completion marker are published.
	w.rendered = rendered
	if w.job.store.speech != "" {
		if err := w.transcribe(); err != nil {
			log.Printf("recording speech failed: %v", err)
		} else {
			w.transcribed = true
		}
	}
	if w.job.store.compressAudio {
		if err := w.compressTracks(); err != nil {
			// A sidecar failure must never discard a playable conference.
			log.Printf("recording %s: keeping WAV audio after compression failure: %v", w.job.id, err)
		} else {
			w.compressed = true
		}
	}
	return nil
}

func (j *recordJob) capture(r *conference) (err error) {
	if err = os.Mkdir(j.path, 0700); err != nil {
		return err
	}
	lock, err := acquireArchive(j.path)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	w := &archiveWriter{job: j, room: r, microphones: make(map[string]*recordAudio), sources: make(map[string]*videoAssembler), video: make(map[string]*recordVideo)}
	defer func() { w.closeStreams(); err = errors.Join(err, w.publish(err)) }()
	checkpoint := time.NewTimer(time.Second)
	defer checkpoint.Stop()
	for slot, p := range r.routes.Load().stages {
		if p != nil {
			r.requestKeyframe(slot, cameraMedia)
			r.requestKeyframe(slot, screenMedia)
		}
	}
	timer := time.NewTimer(time.Until(j.started.Add(j.limit)))
	defer timer.Stop()
	for {
		select {
		case <-checkpoint.C:
			w.duration = j.mediaDuration()
			if w.duration <= 0 {
				checkpoint.Reset(time.Second)
				continue
			}
			if err = w.checkpoint(); err != nil {
				return err
			}
			checkpoint.Reset(5 * time.Second)
		case <-timer.C:
			j.finish()
		case <-j.store.ctx.Done():
			j.finish()
		case <-r.ctx.Done():
			j.finish()
		case f := <-j.inbox:
			if err = w.write(f); err != nil {
				return err
			}
		case <-j.stop:
		}
		if j.state() != "recording" {
			break
		}
	}
	w.duration = j.mediaDuration()
	for len(j.inbox) > 0 {
		if err = w.write(<-j.inbox); err != nil {
			return err
		}
	}
	if j.failed.Load() {
		return errors.New("recording buffer overrun")
	}
	if err = w.checkpoint(); err != nil {
		return err
	}
	return w.finalize()
}
