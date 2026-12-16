// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"encoding/binary"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/meetingmedia"
)

// Mesh frames are intentionally distinct from the six-slot webinar wire
// format. The fixed header is big endian: slot(2), medium(1), reserved(1),
// size(2), send mask(2), publication version(8), session UUID(16).
// An all-zero header is a heartbeat. Medium 3 retires a publication.
const bridgeHeader = 32

func (r *conference) sendBridge(routes *routeTable, p *peer, media int, version uint64, packet []byte) {
	id, err := uuid.Parse(p.id)
	if err != nil {
		return
	}
	frame := make([]byte, bridgeHeader+len(packet))
	binary.BigEndian.PutUint16(frame[:2], uint16(p.slot))
	frame[2] = byte(media)
	binary.BigEndian.PutUint16(frame[4:6], uint16(len(packet)))
	binary.BigEndian.PutUint16(frame[6:8], p.channels.Load().Effective().Send)
	binary.BigEndian.PutUint64(frame[8:16], version)
	copy(frame[16:bridgeHeader], id[:])
	copy(frame[bridgeHeader:], packet)
	for _, out := range routes.bridges {
		select {
		case out.frames <- frame:
		default:
			r.dropped.Add(1)
			// A lost departure would leave a stale remote identity. Reset
			// the slow stream instead of blocking every other subscriber.
			if media == mediaCount {
				out.stop()
			}
		}
	}
}

func (r *conference) bridgeDeparture(p *peer) {
	r.sendBridge(r.routes.Load(), p, mediaCount, r.version.Add(1), nil)
}

// One reader per remote origin owns the decoder and version translations.
// Versions on different SFUs and across restarts are not comparable.
type bridgeSource struct {
	id      uuid.UUID
	peer    *peer
	floor   uint64
	in, out [mediaCount]uint64
}

func (n *Node) consumeBridge(r *conference, f *bridgeFeed, reader io.Reader, timeout *time.Timer) {
	var header [bridgeHeader]byte
	var buf [maxRTPSize]byte
	var packet rtp.Packet
	sources := make([]bridgeSource, r.stageSize)
	refresh := time.Now()
	for f.ctx.Err() == nil {
		if _, err := io.ReadFull(reader, header[:]); err != nil {
			return
		}
		if time.Since(refresh) > 2*time.Second {
			timeout.Reset(12 * time.Second)
			refresh = time.Now()
		}
		if header == [bridgeHeader]byte{} {
			continue
		}
		slot, media := int(binary.BigEndian.Uint16(header[:2])), int(header[2])
		size := int(binary.BigEndian.Uint16(header[4:6]))
		send := binary.BigEndian.Uint16(header[6:8])
		version := binary.BigEndian.Uint64(header[8:16])
		id := uuid.UUID(header[16:bridgeHeader])
		if slot >= len(sources) || media > mediaCount || header[3] != 0 || send > meetingmedia.AllChannels ||
			version == 0 || id == uuid.Nil || size > len(buf) {
			return
		}
		s := &sources[slot]
		if media == mediaCount {
			if size != 0 {
				return
			}
			if s.peer != nil && s.id == id {
				n.mu.Lock()
				if r.bridge.sources[slot] == s.peer {
					delete(r.bridge.sources, slot)
					r.updateRoutes()
				}
				n.mu.Unlock()
			}
			*s = bridgeSource{floor: max(s.floor, version)}
			continue
		}
		if size < 12 {
			return
		}
		if _, err := io.ReadFull(reader, buf[:size]); err != nil {
			return
		}
		if version <= s.floor || packet.Unmarshal(buf[:size]) != nil || len(packet.Payload) == 0 {
			continue
		}
		if s.peer == nil {
			p := n.bridgePublisher(r, f, slot, id.String(), send)
			if p == nil {
				continue
			}
			s.peer, s.id = p, id
		}
		if s.id != id || version < s.in[media] {
			continue
		}
		routes := r.routes.Load()
		if routes.stages[slot] != s.peer {
			continue
		}
		if version != s.in[media] {
			s.in[media], s.out[media] = version, r.version.Add(1)
			if media != audioMedia {
				f.requestKeyframe(slot, media)
			}
		}
		if media == audioMedia && s.peer.channels.Load().Send != send {
			s.peer.channels.Store(&meetingmedia.AudioChannels{Send: send})
		}
		r.deliver(routes, s.peer, media, s.out[media], &packet)
	}
}

func (n *Node) bridgePublisher(r *conference, f *bridgeFeed, slot int, id string, send uint16) *peer {
	n.mu.Lock()
	defer n.mu.Unlock()
	// A cancelled feed may still have buffered frames, and a participant
	// may be rejoining locally. Never evict an existing slot or session.
	if f.ctx.Err() != nil || r.bridge.feeds[f.client.Origin] != f || len(r.peers) == 0 ||
		r.peers[id] != nil || r.routes.Load().stages[slot] != nil {
		return nil
	}
	for _, current := range r.bridge.sources {
		if current.id == id {
			return nil
		}
	}
	p := &peer{id: id, slot: slot, remote: f}
	p.channels.Store(&meetingmedia.AudioChannels{Send: send})
	r.bridge.sources[slot] = p
	r.updateRoutes()
	return p
}
