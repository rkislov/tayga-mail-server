// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pion/opus"
	"github.com/pion/rtp"
)

type speechEngine struct {
	path  string
	siren bool
}

type speechFormat struct {
	path, name           string
	rate, bitrate, clock int
	ms, bytes            int // one native frame, before RTP aggregation
}

func openSpeechEngine(path string) (*speechEngine, error) {
	if path == "" {
		return nil, nil
	}
	info, err := os.Stat(path)
	if !filepath.IsAbs(path) || err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0022 != 0 {
		return nil, errors.New("audio_helper requires a protected absolute executable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--probe")
	cmd.Env = []string{"LANG=C"}
	out, err := cmd.Output()
	const version = "tayga-pcm48-v1 G722 G723 G729"
	reply := strings.TrimSpace(string(out))
	if err != nil || reply != version && reply != version+" G7221" {
		return nil, errors.New("incompatible audio_helper")
	}
	return &speechEngine{path, reply != version}, nil
}

// RTP clocks are not always the decoded sampling rate. In particular G.722
// uses an 8 kHz RTP clock for 16 kHz audio (RFC 3551, section 4.5.2).
func (e *speechEngine) selectAudio(s *rtpStream, params map[string]string) (*rtpStream, string) {
	if s.payload == 0 || s.payload == 8 {
		return s, ""
	}
	if e == nil {
		return nil, ""
	}
	var f speechFormat
	fmtp := ""
	switch {
	case s.payload == 9 && s.codec == "G722/8000":
		f = speechFormat{e.path, "G722", 16000, 64000, 8000, 20, 160}
	case s.payload == 4 && s.codec == "G723/8000":
		if v := params["bitrate"]; v != "" && v != "6300" {
			return nil, ""
		}
		f = speechFormat{e.path, "G723", 8000, 6300, 8000, 30, 24}
		fmtp = "bitrate=6300;annexa=no"
	case s.payload == 18 && s.codec == "G729/8000":
		f = speechFormat{e.path, "G729", 8000, 8000, 8000, 10, 10}
		fmtp = "annexb=no"
	case e.siren && s.payload >= 96 && (s.codec == "G7221/16000" || s.codec == "G7221/32000"):
		rate := 16000
		if s.codec == "G7221/32000" {
			rate = 32000
		}
		bitrate, err := strconv.Atoi(params["bitrate"])
		if err != nil || !(bitrate == 24000 || bitrate == 32000 || bitrate == 48000 && rate == 32000) {
			return nil, ""
		}
		f = speechFormat{e.path, "G7221", rate, bitrate, rate, 20, bitrate / 400}
		fmtp = fmt.Sprint("bitrate=", bitrate)
	default:
		return nil, ""
	}
	s.speech = &f
	return s, fmtp
}

func (e *speechEngine) offer() (string, string) {
	if e == nil {
		return "0 8", "a=ptime:20\r\n"
	}
	types := "0 8 9 4 18"
	attrs := "a=rtpmap:9 G722/8000\r\na=rtpmap:4 G723/8000\r\na=fmtp:4 bitrate=6300;annexa=no\r\na=rtpmap:18 G729/8000\r\na=fmtp:18 annexb=no\r\n"
	if e.siren {
		for i, rb := range [][2]int{{16000, 24000}, {16000, 32000}, {32000, 24000}, {32000, 32000}, {32000, 48000}} {
			pt := 110 + i
			types += fmt.Sprintf(" %d", pt)
			attrs += fmt.Sprintf("a=rtpmap:%d G7221/%d\r\na=fmtp:%d bitrate=%d\r\n", pt, rb[0], pt, rb[1])
		}
	}
	return types, attrs
}

func (e *speechEngine) offered(s *rtpStream) bool {
	if s.payload == 0 || s.payload == 8 {
		return true
	}
	if s.speech == nil || e == nil {
		return false
	}
	if s.payload < 96 {
		return true
	}
	_, a := e.offer()
	return strings.Contains(a, fmt.Sprintf("a=rtpmap:%d %s\r\na=fmtp:%d bitrate=%d\r\n", s.payload, s.codec, s.payload, s.speech.bitrate))
}

type codecProcess struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out io.ReadCloser
}

func (f *speechFormat) start(ctx context.Context, direction string) (*codecProcess, error) {
	cmd := exec.CommandContext(ctx, f.path, direction, f.name, strconv.Itoa(f.rate), strconv.Itoa(f.bitrate))
	cmd.Env = []string{"LANG=C"}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	if err = startMediaProcess(cmd, true); err != nil {
		in.Close()
		out.Close()
		return nil, err
	}
	return &codecProcess{cmd, in, out}, nil
}
func (c *codecProcess) close() {
	_ = c.in.Close()
	_ = c.cmd.Process.Kill()
	_ = c.cmd.Wait()
}
func (c *codecProcess) frame(src, dst []byte) error {
	var size [2]byte
	binary.BigEndian.PutUint16(size[:], uint16(len(src)))
	if _, err := c.in.Write(size[:]); err != nil {
		return err
	}
	if _, err := c.in.Write(src); err != nil {
		return err
	}
	if _, err := io.ReadFull(c.out, size[:]); err != nil {
		return err
	}
	if int(binary.BigEndian.Uint16(size[:])) != len(dst) {
		return errors.New("unexpected codec frame length")
	}
	_, err := io.ReadFull(c.out, dst)
	return err
}

// Accept integral frames only. G.723.1 has two speech sizes, identified
// by the two low bits of the first octet. Annex A/B silence is disabled.
func (f *speechFormat) frames(data []byte, sizes *[12]int) int {
	n := 0
	for len(data) > 0 {
		if (n+1)*f.ms > 120 {
			return 0
		}
		size := f.bytes
		if f.name == "G723" {
			switch data[0] & 3 {
			case 1:
				size = 20
			case 2, 3:
				return 0
			}
		}
		if len(data) < size {
			return 0
		}
		sizes[n] = size
		n++
		data = data[size:]
	}
	return n
}

const wideBytes = 960 * 2 // one 20 ms frame of 48 kHz mono S16LE

func (m *meeting) publishSpeech(ctx context.Context) error {
	a := m.trunk.audio
	f := a.speech
	c, err := f.start(ctx, "decode")
	if err != nil {
		return err
	}
	defer c.close()
	enc, err := opus.NewEncoder(opus.WithChannels(1), opus.WithSampleRate(48000), opus.WithBitrate(32000), opus.WithComplexity(3))
	if err != nil {
		return err
	}
	var buf [2048]byte
	var pcm [wideBytes * 3]byte
	var compressed [1275]byte
	var length int
	var encodeErr error
	encode := m.codec(func() { length, encodeErr = enc.Encode(pcm[:wideBytes], compressed[:]) })
	var sizes [12]int
	var p rtp.Packet
	var seq uint16
	var ssrc, expected uint32
	var started bool
	used := 0
	out := rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(rand.Uint32())}}
	for ctx.Err() == nil {
		n, err := m.readTrunkAudio(ctx, buf[:], 90*time.Second)
		if err != nil {
			return err
		}
		if p.Unmarshal(buf[:n]) != nil || p.Version != 2 || p.PayloadType != a.payload {
			continue
		}
		count := f.frames(p.Payload, &sizes)
		if count == 0 || started && ssrc == p.SSRC && int16(p.SequenceNumber-seq) <= 0 {
			continue
		}
		if !started || ssrc != p.SSRC || p.SequenceNumber != seq+1 || expected != p.Timestamp {
			used = 0
			out.Timestamp = uint32(uint64(p.Timestamp) * 48000 / uint64(f.clock))
			out.Marker = true
		}
		started, seq, ssrc = true, p.SequenceNumber, p.SSRC
		expected = p.Timestamp + uint32(count*f.clock*f.ms/1000)
		data := p.Payload
		for _, size := range sizes[:count] {
			end := used + 96*f.ms
			if err := c.frame(data[:size], pcm[used:end]); err != nil {
				return err
			}
			used = end
			data = data[size:]
			for used >= wideBytes {
				encode()
				if encodeErr != nil {
					return encodeErr
				}
				out.Payload = compressed[:length]
				if err = m.mic.WriteRTP(&out); err != nil {
					return err
				}
				out.Timestamp += 960
				out.SequenceNumber++
				out.Marker = false
				used = copy(pcm[:], pcm[wideBytes:used])
			}
		}
	}
	return ctx.Err()
}

func (m *meeting) playSpeech(ctx context.Context) error {
	a := m.trunk.audio
	f := a.speech
	c, err := f.start(ctx, "encode")
	if err != nil {
		return err
	}
	defer c.close()
	frames := max(1, 20/f.ms)
	duration := time.Duration(frames*f.ms) * time.Millisecond
	step := uint32(frames * f.clock * f.ms / 1000)
	p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: a.payload, SequenceNumber: uint16(rand.Uint32()), Timestamp: rand.Uint32(), SSRC: rand.Uint32(), Marker: true}, Payload: make([]byte, f.bytes*frames)}
	tick := time.NewTicker(duration)
	defer tick.Stop()
	var watch voiceWatch
	var previous time.Time
	var pcm [wideBytes * 3]byte
	var raw [256]byte
	used := 0
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case now := <-tick.C:
			if m.server != nil {
				watch.observe(&m.server.priority, now, time.Now(), duration)
			}
			if !previous.IsZero() {
				if missed := now.Sub(previous).Round(duration)/duration - 1; missed > 0 {
					used = 0
					p.Timestamp += uint32(missed) * step
					p.Marker = true
				}
			}
			previous = now
		}
		need := 96 * f.ms
		for i := range frames {
			for used < need {
				m.mixer.mixPCM(pcm[used : used+wideBytes])
				used += wideBytes
			}
			if err := c.frame(pcm[:need], p.Payload[i*f.bytes:(i+1)*f.bytes]); err != nil {
				return err
			}
			used = copy(pcm[:], pcm[need:used])
		}
		n, err := p.MarshalTo(raw[:])
		if err != nil {
			return err
		}
		if _, err = a.conn.Write(raw[:n]); err != nil {
			return err
		}
		p.Timestamp += step
		p.SequenceNumber++
		p.Marker = false
	}
}
