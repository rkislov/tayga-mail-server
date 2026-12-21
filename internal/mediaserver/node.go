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
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/rtc"
)

const peerLease = 45 * time.Second

type Options struct {
	SummaryModel                                                    string
	Gomon                                                           *Gomon
	CaptionEngine, CaptionModel, CaptionTranslations, CaptionSource string
	CaptionNodes, CaptionNodeCA, CaptionNodeCert, CaptionNodeKey    string
	CaptionRooms, CaptionWarm                                       int
	RecordSpeech, RecordSpeechModel                                 string
	RecordLiveReplica                                               bool
	Listen, PublicIP, Token, CAFile                                 string
	Capacity                                                        int
	RecordHeight, RecordKbps                                        int
	RecordAudio                                                     string
	RecordSite, RecordReplicaSite, RecordReplicaURL                 string
	RecordDir, RecordFFmpeg                                         string
	RecordLimit, RecordRetention                                    time.Duration
}

type Node struct {
	gomon           *Gomon
	captions        *captionPool
	live            *liveArchive
	mu              sync.Mutex
	rooms           map[string]*conference
	generations     map[string]generationMark
	peers, capacity int
	token           string
	api             *webrtc.API
	cameraAPI       *webrtc.API
	http            *http.Client
	closeUDP        func() error
	ctx             context.Context
	cancel          context.CancelFunc
	done            chan struct{}
	recorder        *recordStore
	closeRecorder   sync.Once
	replica         *replicaLink
}

type conference struct {
	instance         string
	gomon            *Gomon
	origins, imports sync.Map
	id, upstream     string
	stageSize        int
	ctx              context.Context
	cancel           context.CancelFunc
	peers            map[string]*peer // protected by Node.mu
	links            map[*cascadeStream]bool
	keepUntil        time.Time
	routes           atomic.Pointer[routeTable]
	listeners        []atomic.Pointer[subscriberList] // indexed by publisher slot in large rooms
	mix              roomMixer
	recording        roomRecorder
	bridge           bridgeRoom
	version          atomic.Uint64
	dropped          atomic.Uint64
	keyframes        chan meetingmedia.Keyframe
	lastRequest      [Capacity][mediaCount]atomic.Int64
}

type peer struct {
	name           string
	link           *gomonPeer
	ready          atomic.Bool
	captionsClosed atomic.Bool
	cameraFormats  rtc.CameraSet
	id             string
	slot           int
	windows        int // zero keeps the original per-source audio/video/screen bundles
	voice          voiceInput
	remote         *bridgeFeed // nil on local WebRTC publishers
	channels       atomic.Pointer[meetingmedia.AudioChannels]
	expires        time.Time
	pc             *webrtc.PeerConnection
	receives       [meetingmedia.MaxVideoWindows][mediaCount]*outboundTrack
	selection      atomic.Pointer[selection]
	publishes      [mediaCount]atomic.Pointer[publishedTrack]
}

type routeTable struct {
	missingCamera rtc.CameraSet
	peers         []*peer
	stages        []*peer
	mixTargets    []*peer
	links         []*cascadeStream
	bridges       []*bridgeOutlet
}

func Start(ctx context.Context, options Options) (*Node, error) {
	if err := configuredGomon(&options); err != nil {
		return nil, err
	}
	if len(options.Token) < 32 || len(options.Token) > 256 || options.Capacity < 1 || options.Capacity > meetingmedia.MaxAudience {
		return nil, meetingmedia.ErrInvalid
	}
	if options.PublicIP != "" {
		ip, err := netip.ParseAddr(options.PublicIP)
		if err != nil || !ip.Is4() || (!ip.IsGlobalUnicast() && !ip.IsLoopback()) {
			return nil, meetingmedia.ErrInvalid
		}
	}
	captions, err := newCaptionPool(options)
	if err != nil {
		return nil, err
	}
	replica, err := newReplicaLink(options)
	if err != nil {
		return nil, err
	}
	client, err := meetingmedia.HTTPClient(options.CAFile)
	if err != nil {
		return nil, err
	}
	settings, closeUDP, err := rtc.ListenUDP(options.Listen, options.PublicIP)
	if err != nil {
		return nil, err
	}
	// A loopback-only SFU has no LAN peers. Avoid creating a multicast
	// listener per session, including during local load tests.
	if addr, err := netip.ParseAddrPort(options.Listen); err == nil && addr.Addr().IsLoopback() && options.PublicIP == "" {
		settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	}
	api, err := mediaAPI(settings)
	if err != nil {
		_ = closeUDP()
		return nil, err
	}
	cameraAPI, err := newMediaAPI(settings, true)
	if err != nil {
		_ = closeUDP()
		return nil, err
	}
	store, err := openRecordStore(options)
	if err != nil {
		_ = closeUDP()
		return nil, err
	}
	live, err := openLiveArchive(options)
	if err != nil {
		store.Close()
		_ = closeUDP()
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	n := &Node{gomon: options.Gomon, live: live, captions: captions,
		recorder: store,
		rooms:    make(map[string]*conference), generations: make(map[string]generationMark), capacity: options.Capacity, token: options.Token,
		api: api, cameraAPI: cameraAPI, http: client, closeUDP: closeUDP, ctx: ctx, cancel: cancel, done: make(chan struct{}),
	}
	if replica != nil {
		n.replica = replica
		store.jobs.Go(n.replicateArchives)
		if live != nil {
			store.jobs.Go(n.watchLive)
		}
	}
	if captions != nil {
		captions.start(ctx)
	}
	go n.maintain()
	return n, nil
}

func (n *Node) Close() {
	n.cancel()
	<-n.done
	if n.captions != nil {
		n.captions.preload.Wait()
	}
	n.closeRecorder.Do(func() { n.recorder.Close() })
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
	if id, ok := strings.CutPrefix(r.URL.Path, livePrefix); ok {
		n.serveLive(w, r, id)
		return
	}
	if id, ok := strings.CutPrefix(r.URL.Path, replicaPrefix); ok {
		n.serveReplica(w, r, id)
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
		health := map[string]any{"ready": true, "peers": peers, "rooms": rooms,
			"capacity": n.capacity, "cascade_packets_dropped": dropped, "generation_inventory": true}
		if n.gomon != nil {
			health["transport"] = "gomon-livekit"
		}
		if n.live != nil {
			health["live_replica_checkpoints"] = n.live.confirmed.Load()
			health["live_replica_retries"] = n.live.retries.Load()
			health["live_replica_lag_ms"] = n.live.lagMS()
		}
		_ = json.NewEncoder(w).Encode(health)
		return
	}
	path, matched := strings.CutPrefix(r.URL.Path, meetingmedia.Path)
	parts := strings.Split(path, "/")
	if !matched || len(parts) < 2 || !validID(parts[0]) || r.URL.EscapedPath() != r.URL.Path {
		http.NotFound(w, r)
		return
	}
	room := parts[0]
	switch {
	case (len(parts) == 2 || len(parts) == 4) && parts[1] == "recordings" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		n.serveArchive(w, r, room, parts[2:])
	case len(parts) == 3 && parts[1] == "restore-recording" && validID(parts[2]) && r.Method == http.MethodPut:
		n.serveRestoreLive(w, r, room, parts[2])
	case len(parts) == 3 && parts[1] == "recordings" && validID(parts[2]):
		n.serveRecording(w, r, room, parts[2])
	case len(parts) == 2 && parts[1] == "bridge" && r.Method == http.MethodGet:
		n.serveBridge(w, r, room)
	case len(parts) == 2 && parts[1] == "inventory" && r.Method == http.MethodGet:
		n.serveInventory(w, r, room)
	case len(parts) == 2 && parts[1] == "generation" && r.Method == http.MethodPut:
		n.advanceGeneration(w, r, room)
	case len(parts) == 2 && parts[1] == "rtp" && r.Method == http.MethodGet:
		n.serveCascade(w, r, room)
	case len(parts) == 2 && parts[1] == "keyframe" && r.Method == http.MethodPost:
		var input meetingmedia.Keyframe
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input) != nil ||
			input.Slot < 0 || input.Slot >= meetingmedia.MaxStageSize || input.Medium < cameraMedia || input.Medium >= mediaCount {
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
		if input.Slot >= conference.stageSize {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Network requests terminate locally. A stale keyframe request
		// must never bounce back through a bridge to another SFU.
		if owner := conference.routes.Load().stages[input.Slot]; owner != nil && owner.remote == nil {
			if track := owner.publishes[input.Medium].Load(); track != nil {
				track.requestKeyframe()
			}
		}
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
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func (n *Node) servePeer(w http.ResponseWriter, r *http.Request, roomID, id string) {
	channels, ok := meetingmedia.ReadChannels(r.Header)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	g, valid := readGeneration(r.Header)
	if !valid {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodPost:
		// Reject obsolete senders early. Only advance the floor after
		// reading and validating the offer, under the reservation lock.
		n.mu.Lock()
		stale := g.stale(n.generations[roomID])
		n.mu.Unlock()
		if stale {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		var offer meetingmedia.Offer
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*meetingmedia.MaxOfferSize)).Decode(&offer) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		offer.Audio = channels
		answer, err := n.connectPeer(r.Context(), roomID, id, offer, g)
		if err != nil {
			code := http.StatusServiceUnavailable
			switch {
			case errors.Is(err, meetingmedia.ErrGeneration):
				code = http.StatusPreconditionFailed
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
		g.acknowledge(w.Header())
		if offer.Bridges != nil || offer.BridgeOrigin != "" {
			w.Header().Set(meetingmedia.BridgesHeader, "1")
		}
		w.Header().Set("Content-Type", "application/json")
		if channels != nil {
			w.Header().Set(meetingmedia.AudioHeader, channels.Header())
		}
		_ = json.NewEncoder(w).Encode(meetingmedia.Answer{SDP: answer})
	case http.MethodPut, http.MethodDelete:
		bridges, valid := readBridges(r)
		if !valid {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var slots []int
		if r.Method == http.MethodPut && r.ContentLength != 0 {
			slots, valid = readSubscriptions(http.MaxBytesReader(w, r.Body, 1024))
			if !valid {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		n.mu.Lock()
		room := n.rooms[roomID]
		if bridges != nil && room != nil && !room.acceptsBridges(bridges) {
			n.mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if slots != nil && room != nil && room.peers[id] != nil {
			p := room.peers[id]
			if g.stale(n.generations[roomID]) {
				n.mu.Unlock()
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			if !p.validSubscriptions(slots, room.stageSize) {
				n.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if p.pc == nil && g.number == n.generations[roomID].number {
				n.mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				return
			}
		}
		if err := n.acceptGeneration(roomID, g); err != nil {
			n.mu.Unlock()
			generationError(w, err)
			return
		}
		// A generation change may have removed the provisional peer.
		var p *peer
		var closing *webrtc.PeerConnection
		var changed []*subscription
		if room != nil {
			p = room.peers[id]
		}
		if p != nil {
			if r.Method == http.MethodPut {
				if bridges != nil {
					n.setBridges(room, bridges)
					w.Header().Set(meetingmedia.BridgesHeader, "1")
				}
				if slots != nil {
					changed = room.subscribe(p, slots)
				}
				p.expires = time.Now().Add(peerLease)
				if channels != nil {
					p.channels.Store(channels)
					if h := room.mix.captions; h != nil && channels.Effective().Listen&1 == 0 {
						h.revoke(p)
					}
					w.Header().Set(meetingmedia.AudioHeader, channels.Header())
				}
			} else {
				// Don't let a takeover interleave the check and detach.
				closing = n.detach(room, p, time.Now())
			}
		}
		n.mu.Unlock()
		g.acknowledge(w.Header())
		if r.Method == http.MethodPut {
			if p == nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set(meetingmedia.SpeakerHeader, room.activeSpeaker(p))
		}
		if closing != nil {
			_ = closing.Close()
		}
		for _, binding := range changed {
			room.requestForLane(p, binding.lane, cameraMedia)
			room.requestForLane(p, binding.lane, screenMedia)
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
	room := &conference{gomon: n.gomon, instance: uuid.NewString(),
		id: id, upstream: upstream, stageSize: stageSize, ctx: ctx, cancel: cancel, peers: make(map[string]*peer), links: make(map[*cascadeStream]bool),
		keepUntil: time.Now().Add(peerLease),
	}
	if stageSize > meetingmedia.StageSize {
		room.listeners = make([]atomic.Pointer[subscriberList], stageSize)
	}
	if n.captions != nil {
		room.mix.captions = n.captions.room(ctx, upstream != "", stageSize)
	}
	room.updateRoutes()
	n.rooms[id] = room
	if upstream != "" {
		room.keyframes = make(chan meetingmedia.Keyframe, stageSize*mediaCount)
		go n.pullCascade(room)
		go n.relayKeyframes(room)
	}
	return room, nil
}

func (n *Node) connect(ctx context.Context, roomID, id string, offer meetingmedia.Offer) (string, error) {
	return n.connectPeer(ctx, roomID, id, offer, commandGeneration{})
}

func (n *Node) connectPeer(ctx context.Context, roomID, id string, offer meetingmedia.Offer, g commandGeneration) (string, error) {
	stageSize := offer.StageSize
	if stageSize == 0 {
		stageSize = meetingmedia.WebinarStageSize
	}
	var bridges *meetingmedia.Bridges
	if offer.BridgeOrigin != "" || len(offer.Bridges) > 0 {
		bridges = &meetingmedia.Bridges{StageSize: stageSize, BridgeOrigin: offer.BridgeOrigin, Bridges: offer.Bridges}
		if !validBridges(bridges) {
			return "", meetingmedia.ErrInvalid
		}
	}
	if stageSize < 1 || stageSize > meetingmedia.MaxStageSize || offer.Slot < -1 || offer.Slot >= stageSize ||
		stageSize > meetingmedia.StageSize && offer.Slot < 0 ||
		(offer.Upstream != "" && (stageSize != meetingmedia.WebinarStageSize || offer.Slot != -1 || !meetingmedia.ValidOrigin(offer.Upstream))) ||
		!validOffer(offer.SDP, offer.Slot, stageSize, offer.VideoWindows) {
		return "", meetingmedia.ErrInvalid
	}
	n.mu.Lock()
	if room := n.rooms[roomID]; room != nil && bridges != nil && !room.acceptsBridges(bridges) {
		n.mu.Unlock()
		return "", meetingmedia.ErrInvalid
	}
	if err := n.acceptGeneration(roomID, g); err != nil {
		n.mu.Unlock()
		return "", err
	}
	if n.peers >= n.capacity {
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
	p := &peer{id: id, name: speakerLabel(offer.SpeakerName), slot: offer.Slot, windows: offer.VideoWindows, expires: time.Now().Add(peerLease)}
	p.channels.Store(offer.Audio)
	room.peers[id] = p
	if bridges != nil {
		n.setBridges(room, bridges)
	}
	n.peers++
	n.mu.Unlock()
	setup, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	stop := context.AfterFunc(n.ctx, cancel)
	defer stop()
	answer, err := n.negotiate(setup, room, p, offer.SDP, g)
	if err != nil {
		n.remove(room, p)
	}
	return answer, err
}

func (r *conference) updateRoutes() {
	table := &routeTable{stages: make([]*peer, r.stageSize), links: make([]*cascadeStream, 0, len(r.links))}
	for slot, p := range r.bridge.sources {
		table.stages[slot] = p
	}
	for _, out := range r.bridge.outputs {
		table.bridges = append(table.bridges, out)
	}
	if r.stageSize <= meetingmedia.StageSize {
		table.peers = make([]*peer, 0, len(r.peers))
	}
	for _, p := range r.peers {
		if p.pc != nil {
			if !p.cameraFormats.AVC {
				table.missingCamera.AVC = true
			}
			if !p.cameraFormats.HEVC {
				table.missingCamera.HEVC = true
			}
			if r.stageSize <= meetingmedia.StageSize {
				table.peers = append(table.peers, p)
			} else if p.windows > 0 {
				table.mixTargets = append(table.mixTargets, p)
			}
			if p.slot >= 0 {
				delete(r.bridge.sources, p.slot)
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
	p.ready.Store(false)
	room.closeGomon(p.link)
	p.captionsClosed.Store(true)
	if h := room.mix.captions; h != nil {
		h.remove(p, nil)
	}
	room.stopOwnerRecording(p.id)
	if p.pc != nil && len(room.bridge.outputs) > 0 {
		room.bridgeDeparture(p)
	}
	if len(room.peers) == 0 {
		room.bridge.stop()
	}
	if p.selection.Load() != nil {
		room.subscribe(p, nil)
	}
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
	var retired []*conference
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
			if floor, ok := n.generations[id]; ok {
				floor.until = now.Add(generationRetention)
				n.generations[id] = floor
			}
			room.cancel()
			room.bridge.stop()
			retired = append(retired, room)
		}
	}
	for id, floor := range n.generations {
		if shutdown || n.rooms[id] == nil && !now.Before(floor.until) {
			delete(n.generations, id)
		}
	}
	n.mu.Unlock()
	for _, room := range retired {
		room.bridge.workers.Wait()
		room.stopMixer()
		room.finishRecording()
	}
	for _, pc := range closePeers {
		_ = pc.Close()
	}
}
