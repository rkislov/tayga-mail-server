package sipserver

import (
	"context"
	"encoding/binary"
	"sync"
	"time"

	"github.com/gotranspile/g722"
	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/storage"
	"github.com/zaf/g711"
)

const voicemailSeconds = 90

type audioCapture struct {
	decoder *g722.Decoder
	mu      sync.Mutex
	pcm     []byte
	first   uint32
	seen    bool
	limit   int
}

func (c *audioCapture) appendRTP(data []byte) {
	var packet rtp.Packet
	if packet.Unmarshal(data) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var pcm []byte
	switch packet.PayloadType {
	case 9:
		if c.decoder == nil {
			c.decoder = g722.NewDecoder(g722.Rate64000, g722.FlagSampleRate8000)
		}
		samples := make([]int16, len(packet.Payload))
		n := c.decoder.Decode(samples, packet.Payload)
		pcm = make([]byte, n*2)
		for i, v := range samples[:n] {
			binary.LittleEndian.PutUint16(pcm[2*i:], uint16(v))
		}
	case 0:
		pcm = g711.DecodeUlaw(packet.Payload)
	case 8:
		pcm = g711.DecodeAlaw(packet.Payload)
	default:
		return
	}
	if !c.seen {
		c.first, c.seen = packet.Timestamp, true
	}
	offset := int(int32(packet.Timestamp-c.first)) * 2
	if offset < 0 || offset >= c.limit {
		return
	}
	size := min(len(pcm), c.limit-offset)
	end := offset + size
	if end > len(c.pcm) {
		c.pcm = append(c.pcm, make([]byte, end-len(c.pcm))...)
	}
	copy(c.pcm[offset:end], pcm)
}

func (c *audioCapture) snapshot() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.pcm...)
}

func wavePCM(pcm []byte, channels int) []byte {
	out := make([]byte, 44+len(pcm))
	copy(out, "RIFF")
	copy(out[8:], "WAVEfmt ")
	copy(out[36:], "data")
	be := binary.LittleEndian
	be.PutUint32(out[4:], uint32(len(out)-8))
	be.PutUint32(out[16:], 16)
	be.PutUint16(out[20:], 1)
	be.PutUint16(out[22:], uint16(channels))
	be.PutUint32(out[24:], 8000)
	be.PutUint32(out[28:], uint32(16000*channels))
	be.PutUint16(out[32:], uint16(2*channels))
	be.PutUint16(out[34:], 16)
	be.PutUint32(out[40:], uint32(len(pcm)))
	copy(out[44:], pcm)
	return out
}

func (s *Server) persistAudio(m storage.SIPMedia, pcm []byte, channels int) {
	if len(pcm) == 0 {
		return
	}
	m.Seconds = (len(pcm) + 16000*channels - 1) / (16000 * channels)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := s.store.SaveSIPMedia(ctx, m, wavePCM(pcm, channels)); err != nil {
		s.log.Warn("cannot store SIP audio", "kind", m.Kind, "error", err)
	}
}

// Both G.711 and G.722 at 64 kbit/s use an 8 kHz RTP clock. The recording
// preserves wideband samples at 16 kHz per channel, including codec changes.
const stereoTick = 8 // bytes per RTP tick
type recordingLeg struct {
	ssrc, first uint32
	base        int64
	started     bool
	decoder     *g722.Decoder
}
type recordingBlock struct {
	part int
	pcm  []byte
}
type conversation struct {
	start           time.Time
	mu              sync.Mutex
	legs            [2]recordingLeg
	part, used      int
	buf             []byte
	queue           chan recordingBlock
	closed, overrun bool
}

func (c *conversation) flush(n int) {
	if c.overrun || n == 0 {
		return
	}
	select {
	case c.queue <- recordingBlock{c.part, c.buf[:n]}:
		c.part++
		c.buf = append(make([]byte, 0, storage.RecordingBlock+16000), c.buf[n:]...)
		c.used = max(0, c.used-n)
	default:
		// Do not block the RTP forwarder or orphan a later segment on a DB stall.
		c.overrun = true
	}
}
func (c *conversation) receive(side int, data []byte, elapsed time.Duration) {
	var p rtp.Packet
	if p.Unmarshal(data) != nil || len(p.Payload) == 0 || len(p.Payload) > 1600 || (p.PayloadType != 0 && p.PayloadType != 8 && p.PayloadType != 9) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.overrun {
		return
	}
	l := &c.legs[side]
	now := elapsed.Microseconds() / 125
	if !l.started || l.ssrc != p.SSRC {
		*l = recordingLeg{started: true, base: now, ssrc: p.SSRC, first: p.Timestamp}
	}
	tick := l.base + int64(int32(p.Timestamp-l.first))
	// Bound gaps by real elapsed time. Resync if a device resets its RTP clock.
	if tick > now+8000 || tick < now-8000 {
		l.base, l.first, tick = now, p.Timestamp, now
	}
	offset := int(tick*stereoTick) - c.part*storage.RecordingBlock
	if offset < 0 {
		return
	}
	end := offset + len(p.Payload)*stereoTick
	// Keep 200 ms of overlap for the opposite leg before sealing a block.
	for end > storage.RecordingBlock+12800 {
		if len(c.buf) < storage.RecordingBlock {
			c.buf = append(c.buf, make([]byte, storage.RecordingBlock-len(c.buf))...)
		}
		c.flush(storage.RecordingBlock)
		if c.overrun {
			return
		}
		offset -= storage.RecordingBlock
		end -= storage.RecordingBlock
	}
	if end > len(c.buf) {
		c.buf = append(c.buf, make([]byte, end-len(c.buf))...)
	}
	c.used = max(c.used, end)
	var samples [3200]int16
	if p.PayloadType == 9 {
		if l.decoder == nil {
			l.decoder = g722.NewDecoder(g722.Rate64000, 0)
		}
		l.decoder.Decode(samples[:], p.Payload)
	} else {
		l.decoder = nil
		for i, b := range p.Payload {
			v := g711.DecodeUlawFrame(b)
			if p.PayloadType == 8 {
				v = g711.DecodeAlawFrame(b)
			}
			samples[i*2], samples[i*2+1] = v, v
		}
	}
	for i, v := range samples[:2*len(p.Payload)] {
		binary.LittleEndian.PutUint16(c.buf[offset+2*side+4*i:], uint16(v))
	}
}
func (c *conversation) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.used > storage.RecordingBlock {
		c.flush(storage.RecordingBlock)
	}
	c.flush(c.used)
	close(c.queue)
}
func (s *Server) startRecording(record *storage.SIPCall) (*conversation, <-chan struct{}) {
	c := &conversation{start: time.Now(), queue: make(chan recordingBlock, 4)}
	m := storage.SIPMedia{ID: record.ID, TenantID: record.TenantID, Kind: "recording", Caller: record.CallerExtension, Recipient: record.CalleeExtension, CreatedAt: c.start.Unix()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for b := range c.queue {
			size := int64(b.part)*storage.RecordingBlock + int64(len(b.pcm))
			header := wavePCM(nil, 2)
			binary.LittleEndian.PutUint32(header[4:], uint32(36+size))
			binary.LittleEndian.PutUint32(header[24:], 16000)
			binary.LittleEndian.PutUint32(header[28:], 64000)
			binary.LittleEndian.PutUint32(header[40:], uint32(size))
			m.Seconds = int((size + 63999) / 64000)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			err := s.store.AppendSIPRecording(ctx, m, b.part, header, b.pcm)
			cancel()
			if err != nil {
				s.log.Error("SIP recording interrupted", "part", b.part, "error", err)
				return
			}
		}
	}()
	return c, done
}

func (s *Server) recordConversation(record *storage.SIPCall, relay *mediaRelay) func() {
	c, done := s.startRecording(record)
	for i := range 2 {
		relay.ends[i].streams[0].tap.Store(&rtpObserver{receive: func(data []byte) { c.receive(i, data, time.Since(c.start)) }})
	}
	return func() {
		for i := range 2 {
			relay.ends[i].streams[0].tap.Store(nil)
		}
		c.finish()
		<-done
		if c.overrun {
			s.log.Error("SIP recording writer stalled", "part", c.part)
		}
	}
}
