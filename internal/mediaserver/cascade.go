package mediaserver

import (
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"time"

	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/meetingmedia"
)

const (
	maxRTPSize  = 2048
	frameHeader = 12
)

type cascadeStream struct {
	packets chan []byte
}

func encodeFrame(slot, media int, version uint64, packet []byte) []byte {
	frame := make([]byte, frameHeader+len(packet))
	frame[0], frame[1] = byte(slot), byte(media)
	binary.BigEndian.PutUint16(frame[2:4], uint16(len(packet)))
	binary.BigEndian.PutUint64(frame[4:12], version)
	copy(frame[frameHeader:], packet)
	return frame
}

func (n *Node) serveCascade(w http.ResponseWriter, r *http.Request, id string) {
	n.mu.Lock()
	room, err := n.getRoom(id, "", meetingmedia.WebinarStageSize)
	if err != nil || len(room.links) >= 32 {
		n.mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	link := &cascadeStream{packets: make(chan []byte, 256)}
	room.links[link] = true
	room.updateRoutes()
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		delete(room.links, link)
		room.updateRoutes()
		n.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	control := http.NewResponseController(w)
	if control.Flush() != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-room.ctx.Done():
			return
		case packet := <-link.packets:
			_ = control.SetWriteDeadline(time.Now().Add(4 * time.Second))
			if _, err := w.Write(packet); err != nil || control.Flush() != nil {
				return
			}
			_ = control.SetWriteDeadline(time.Time{})
		}
	}
}

func (n *Node) pullCascade(room *conference) {
	client := meetingmedia.Client{Origin: room.upstream, Token: n.token, HTTP: n.http}
	for room.ctx.Err() == nil {
		response, err := client.Request(room.ctx, http.MethodGet, room.id+"/rtp", nil)
		if err == nil {
			room.consumeCascade(response.Body)
			_ = response.Body.Close()
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-room.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (r *conference) consumeCascade(input io.Reader) {
	var header [frameHeader]byte
	buf := make([]byte, maxRTPSize)
	var packet rtp.Packet
	var sources, translated [Capacity][mediaCount]uint64
	for r.ctx.Err() == nil {
		if _, err := io.ReadFull(input, header[:]); err != nil {
			return
		}
		slot, media := int(header[0]), int(header[1])
		size := int(binary.BigEndian.Uint16(header[2:4]))
		version := binary.BigEndian.Uint64(header[4:12])
		if slot >= r.stageSize || media >= mediaCount || size < 12 || size > len(buf) || version == 0 {
			return
		}
		if _, err := io.ReadFull(input, buf[:size]); err != nil {
			return
		}
		if packet.Unmarshal(buf[:size]) != nil || len(packet.Payload) == 0 {
			continue
		}
		if version < sources[slot][media] {
			continue
		}
		if version != sources[slot][media] {
			sources[slot][media] = version
			translated[slot][media] = r.version.Add(1)
		}
		if h := r.mix.captions; h != nil && media == audioMedia && h.running.Load() != nil && slot < len(h.audience) {
			r.ingestAudio(h.audience[slot], &packet)
		}
		if r.gomon != nil {
			r.importPacket(nil, slot, media, translated[slot][media], &packet)
			continue
		}
		r.forward(r.routes.Load(), slot, media, translated[slot][media], &packet)
	}
}

func (n *Node) relayKeyframes(room *conference) {
	client := meetingmedia.Client{Origin: room.upstream, Token: n.token, HTTP: n.http}
	for {
		select {
		case <-room.ctx.Done():
			return
		case request := <-room.keyframes:
			ctx, cancel := context.WithTimeout(room.ctx, time.Second)
			_ = client.Call(ctx, http.MethodPost, room.id+"/keyframe", request, nil)
			cancel()
		}
	}
}
