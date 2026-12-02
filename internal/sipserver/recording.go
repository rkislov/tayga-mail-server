package sipserver

import (
	"context"
	"encoding/binary"
	"sync"
	"time"

	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/storage"
	"github.com/zaf/g711"
)

const recordingSeconds = 600
const voicemailSeconds = 90

type audioCapture struct {
	mu    sync.Mutex
	pcm   []byte
	first uint32
	seen  bool
	limit int
}

func (c *audioCapture) appendRTP(data []byte) {
	var packet rtp.Packet
	if packet.Unmarshal(data) != nil {
		return
	}
	var pcm []byte
	switch packet.PayloadType {
	case 0:
		pcm = g711.DecodeUlaw(packet.Payload)
	case 8:
		pcm = g711.DecodeAlaw(packet.Payload)
	default:
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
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

func (s *Server) recordConversation(record *storage.SIPCall, relay *mediaRelay) func() {
	left, right := &audioCapture{limit: 16000 * recordingSeconds}, &audioCapture{limit: 16000 * recordingSeconds}
	first, second := &relay.ends[0].streams[0], &relay.ends[1].streams[0]
	first.tap.Store(&rtpObserver{receive: left.appendRTP})
	second.tap.Store(&rtpObserver{receive: right.appendRTP})
	started := time.Now().Unix()
	return func() {
		first.tap.Store(nil)
		second.tap.Store(nil)
		a, b := left.snapshot(), right.snapshot()
		pcm := make([]byte, 2*max(len(a), len(b)))
		for i := 0; i < len(a); i += 2 {
			copy(pcm[i*2:i*2+2], a[i:i+2])
		}
		for i := 0; i < len(b); i += 2 {
			copy(pcm[i*2+2:i*2+4], b[i:i+2])
		}
		s.persistAudio(storage.SIPMedia{ID: record.ID, TenantID: record.TenantID, Kind: "recording", Caller: record.CallerExtension, Recipient: record.CalleeExtension, CreatedAt: started}, pcm, 2)
	}
}
