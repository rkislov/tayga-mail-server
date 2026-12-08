// Package mediaserver runs a WebRTC SFU node with a private signaling and cascade API.
package mediaserver

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/rtc"
)

const peerLease = 45 * time.Second

type Options struct {
	Listen, PublicIP, Token, CAFile string
	Capacity                        int
}

type Node struct {
	mu              sync.Mutex
	rooms           map[string]*conference
	peers, capacity int
	token           string
	api             *webrtc.API
	http            *http.Client
	closeUDP        func() error
	ctx             context.Context
	cancel          context.CancelFunc
	done            chan struct{}
}

type conference struct {
	id, upstream string
	stageSize    int
	ctx          context.Context
	cancel       context.CancelFunc
	peers        map[string]*peer // protected by Node.mu
	links        map[*cascadeStream]bool
	keepUntil    time.Time
	routes       atomic.Pointer[routeTable]
	version      atomic.Uint64
	dropped      atomic.Uint64
	keyframes    chan meetingmedia.Keyframe
	lastRequest  [Capacity][mediaCount]atomic.Int64
}

type peer struct {
	id        string
	slot      int
	expires   time.Time
	pc        *webrtc.PeerConnection
	receives  [Capacity][mediaCount]*outboundTrack
	publishes [mediaCount]atomic.Pointer[publishedTrack]
}

type routeTable struct {
	peers  []*peer
	stages [Capacity]*peer
	links  []*cascadeStream
}

func Start(ctx context.Context, options Options) (*Node, error) {
	if len(options.Token) < 32 || len(options.Token) > 256 || options.Capacity < 1 || options.Capacity > meetingmedia.MaxAudience {
		return nil, meetingmedia.ErrInvalid
	}
	if options.PublicIP != "" {
		ip, err := netip.ParseAddr(options.PublicIP)
		if err != nil || !ip.Is4() || (!ip.IsGlobalUnicast() && !ip.IsLoopback()) {
			return nil, meetingmedia.ErrInvalid
		}
	}
	client, err := meetingmedia.HTTPClient(options.CAFile)
	if err != nil {
		return nil, err
	}
	settings, closeUDP, err := rtc.ListenUDP(options.Listen, options.PublicIP)
	if err != nil {
		return nil, err
	}
	api, err := mediaAPI(settings)
	if err != nil {
		_ = closeUDP()
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	n := &Node{
		rooms: make(map[string]*conference), capacity: options.Capacity, token: options.Token,
		api: api, http: client, closeUDP: closeUDP, ctx: ctx, cancel: cancel, done: make(chan struct{}),
	}
	go n.maintain()
	return n, nil
}

func (n *Node) Close() {
	n.cancel()
	<-n.done
}

func (n *Node) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	supplied := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	expected := sha256.Sum256([]byte("Bearer " + n.token))
	if subtle.ConstantTimeCompare(supplied[:], expected[:]) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if n.ctx.Err() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
		n.mu.Lock()
		peers, rooms := n.peers, len(n.rooms)
		var dropped uint64
		for _, room := range n.rooms {
			dropped += room.dropped.Load()
		}
		n.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ready": true, "peers": peers, "rooms": rooms,
			"capacity": n.capacity, "cascade_packets_dropped": dropped})
		return
	}
	path, matched := strings.CutPrefix(r.URL.Path, meetingmedia.Path)
	parts := strings.Split(path, "/")
	if !matched || len(parts) < 2 || !validID(parts[0]) {
		http.NotFound(w, r)
		return
	}
	room := parts[0]
	switch {
	case len(parts) == 2 && parts[1] == "rtp" && r.Method == http.MethodGet:
		n.serveCascade(w, r, room)
	case len(parts) == 2 && parts[1] == "keyframe" && r.Method == http.MethodPost:
		var input meetingmedia.Keyframe
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input) != nil ||
			input.Slot < 0 || input.Slot >= Capacity || input.Medium < cameraMedia || input.Medium >= mediaCount {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		n.mu.Lock()
		conference := n.rooms[room]
		n.mu.Unlock()
		if conference == nil || conference.upstream != "" {
			http.NotFound(w, r)
			return
		}
		conference.requestKeyframe(input.Slot, input.Medium)
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 3 && parts[1] == "peers" && validID(parts[2]):
		n.servePeer(w, r, room, parts[2])
	default:
		http.NotFound(w, r)
	}
}

func validID(value string) bool {
	if len(value) != 36 {
		return false
	}
	_, err := uuid.Parse(value)
	return err == nil
}

func (n *Node) servePeer(w http.ResponseWriter, r *http.Request, roomID, id string) {
	switch r.Method {
	case http.MethodPost:
		var offer meetingmedia.Offer
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*meetingmedia.MaxOfferSize)).Decode(&offer) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		answer, err := n.connect(r.Context(), roomID, id, offer)
		if err != nil {
			code := http.StatusServiceUnavailable
			switch {
			case errors.Is(err, meetingmedia.ErrCapacity):
				code = http.StatusTooManyRequests
			case errors.Is(err, meetingmedia.ErrConflict):
				code = http.StatusConflict
			case errors.Is(err, meetingmedia.ErrInvalid):
				code = http.StatusBadRequest
			}
			w.WriteHeader(code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(meetingmedia.Answer{SDP: answer})
	case http.MethodPut, http.MethodDelete:
		n.mu.Lock()
		room := n.rooms[roomID]
		var p *peer
		if room != nil {
			p = room.peers[id]
		}
		if r.Method == http.MethodPut && p != nil {
			p.expires = time.Now().Add(peerLease)
		}
		n.mu.Unlock()
		if r.Method == http.MethodPut && p == nil {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodDelete && p != nil {
			n.remove(room, p)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "POST, PUT, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (n *Node) getRoom(id, upstream string, stageSize int) (*conference, error) {
	if room := n.rooms[id]; room != nil {
		if room.upstream != upstream || room.stageSize != stageSize {
			return nil, meetingmedia.ErrConflict
		}
		return room, nil
	}
	if len(n.rooms) >= max(128, n.capacity) {
		return nil, meetingmedia.ErrCapacity
	}
	ctx, cancel := context.WithCancel(n.ctx)
	room := &conference{
		id: id, upstream: upstream, stageSize: stageSize, ctx: ctx, cancel: cancel, peers: make(map[string]*peer), links: make(map[*cascadeStream]bool),
		keepUntil: time.Now().Add(peerLease), keyframes: make(chan meetingmedia.Keyframe, stageSize*mediaCount),
	}
	room.routes.Store(&routeTable{})
	n.rooms[id] = room
	if upstream != "" {
		go n.pullCascade(room)
		go n.relayKeyframes(room)
	}
	return room, nil
}

func (n *Node) connect(ctx context.Context, roomID, id string, offer meetingmedia.Offer) (string, error) {
	stageSize := offer.StageSize
	if stageSize == 0 {
		stageSize = meetingmedia.WebinarStageSize
	}
	if stageSize < 1 || stageSize > Capacity || offer.Slot < -1 || offer.Slot >= stageSize ||
		(offer.Upstream != "" && (stageSize != meetingmedia.WebinarStageSize || offer.Slot != -1 || !meetingmedia.ValidOrigin(offer.Upstream))) ||
		!validOffer(offer.SDP, offer.Slot, stageSize) {
		return "", meetingmedia.ErrInvalid
	}
	n.mu.Lock()
	if n.ctx.Err() != nil || n.peers >= n.capacity {
		n.mu.Unlock()
		return "", meetingmedia.ErrCapacity
	}
	room, err := n.getRoom(roomID, offer.Upstream, stageSize)
	if err != nil {
		n.mu.Unlock()
		return "", err
	}
	for _, current := range room.peers {
		if current.id == id || (offer.Slot >= 0 && current.slot == offer.Slot) {
			n.mu.Unlock()
			return "", meetingmedia.ErrConflict
		}
	}
	p := &peer{id: id, slot: offer.Slot, expires: time.Now().Add(peerLease)}
	room.peers[id] = p
	n.peers++
	n.mu.Unlock()
	setup, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	stop := context.AfterFunc(n.ctx, cancel)
	defer stop()
	answer, err := n.negotiate(setup, room, p, offer.SDP)
	if err != nil {
		n.remove(room, p)
	}
	return answer, err
}

func (r *conference) updateRoutes() {
	table := &routeTable{peers: make([]*peer, 0, len(r.peers)), links: make([]*cascadeStream, 0, len(r.links))}
	for _, p := range r.peers {
		if p.pc != nil {
			table.peers = append(table.peers, p)
			if p.slot >= 0 {
				table.stages[p.slot] = p
			}
		}
	}
	for link := range r.links {
		table.links = append(table.links, link)
	}
	r.routes.Store(table)
}

func (n *Node) remove(room *conference, p *peer) {
	n.mu.Lock()
	pc := n.detach(room, p, time.Now())
	n.mu.Unlock()
	if pc != nil {
		_ = pc.Close()
	}
}

func (n *Node) detach(room *conference, p *peer, now time.Time) *webrtc.PeerConnection {
	if room.peers[p.id] != p {
		return nil
	}
	delete(room.peers, p.id)
	n.peers--
	room.keepUntil = now.Add(peerLease)
	room.updateRoutes()
	return p.pc
}

func (n *Node) maintain() {
	defer close(n.done)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-n.ctx.Done():
			n.reap(time.Now(), true)
			n.http.CloseIdleConnections()
			_ = n.closeUDP()
			return
		case now := <-ticker.C:
			n.reap(now, false)
		}
	}
}

func (n *Node) reap(now time.Time, shutdown bool) {
	n.mu.Lock()
	var closePeers []*webrtc.PeerConnection
	for id, room := range n.rooms {
		for _, p := range room.peers {
			if shutdown || !now.Before(p.expires) {
				if pc := n.detach(room, p, now); pc != nil {
					closePeers = append(closePeers, pc)
				}
			}
		}
		if shutdown || len(room.peers) == 0 && len(room.links) == 0 && !now.Before(room.keepUntil) {
			delete(n.rooms, id)
			room.cancel()
		}
	}
	n.mu.Unlock()
	for _, pc := range closePeers {
		_ = pc.Close()
	}
}
