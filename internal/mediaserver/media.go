package mediaserver

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/rtc"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

const (
	audioMedia = iota
	cameraMedia
	screenMedia
	mediaCount
	Capacity = meetingmedia.StageSize
)

var trackNames = [mediaCount]string{"audio", "camera", "screen"}
var mediaKinds = [mediaCount]webrtc.RTPCodecType{webrtc.RTPCodecTypeAudio, webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeVideo}

var opus = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1",
}
var vp8 = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeVP8, ClockRate: 90000,
	RTCPFeedback: []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}},
}

func mediaAPI(settings webrtc.SettingEngine) (*webrtc.API, error) {
	return newMediaAPI(settings, false)
}

func newMediaAPI(settings webrtc.SettingEngine, dual bool) (*webrtc.API, error) {
	var engine webrtc.MediaEngine
	if dual {
		if err := (rtc.CameraSet{AVC: true, HEVC: true}).Register(&engine, vp8.RTCPFeedback); err != nil {
			return nil, err
		}
	}
	if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: opus, PayloadType: 111}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: vp8, PayloadType: 96}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	return webrtc.NewAPI(webrtc.WithMediaEngine(&engine), webrtc.WithSettingEngine(settings)), nil
}

type outboundTrack struct {
	camera             *rtc.CameraTrack
	local              *webrtc.TrackLocalStaticRTP
	mu                 sync.Mutex
	binding            *subscription
	version            uint64
	seqOffset, lastSeq uint16
	tsOffset, lastTS   uint32
}

type publishedTrack struct {
	version      uint64
	track        *webrtc.TrackRemote
	pc           *webrtc.PeerConnection
	keyframeMu   sync.Mutex
	lastKeyframe time.Time
}

type feedbackChannel struct {
	lane, media int
	sender      *webrtc.RTPSender
}

func (n *Node) negotiate(ctx context.Context, room *conference, peer *peer, offer string, g commandGeneration) (string, error) {
	api := n.api
	var formats rtc.CameraSet
	if n.cameraAPI != nil && peer.slot >= 0 && n.gomon == nil {
		formats = rtc.CameraOffer(offer)
	}
	dual := formats.AVC || formats.HEVC
	if dual {
		api = n.cameraAPI
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{BundlePolicy: webrtc.BundlePolicyMaxBundle})
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = pc.Close()
		}
	}()
	var feedback []feedbackChannel
	inbound := make(map[*webrtc.RTPReceiver]int, mediaCount)
	if peer.slot >= 0 {
		for media, kind := range mediaKinds {
			transceiver, err := pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
			if err != nil {
				return "", err
			}
			inbound[transceiver.Receiver()] = media
		}
	}
	var receives [meetingmedia.MaxVideoWindows][mediaCount]*outboundTrack
	lanes := room.stageSize
	if room.stageSize > meetingmedia.StageSize {
		lanes = peer.subscriptionLimit()
	}
	for slot := range lanes {
		if room.stageSize <= meetingmedia.StageSize && slot == peer.slot {
			continue
		}
		for media := range mediaCount {
			// A windowed client has one room-wide audio track and one
			// screen-share track. Remaining positions carry cameras only.
			if peer.windows > 0 && slot != 0 && media != cameraMedia {
				continue
			}
			codec := vp8
			if media == audioMedia {
				codec = opus
			}
			streamID := fmt.Sprintf("slot-%d", slot)
			local, err := webrtc.NewTrackLocalStaticRTP(codec, streamID+"-"+trackNames[media], streamID)
			if err != nil {
				return "", err
			}
			out := &outboundTrack{local: local}
			var send webrtc.TrackLocal = local
			if dual && media == cameraMedia {
				out.camera, err = formats.Track(local)
				if err != nil {
					return "", err
				}
				send = out.camera
			}
			transceiver, err := pc.AddTransceiverFromTrack(send, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
			if err != nil {
				return "", err
			}
			receives[slot][media] = out
			feedback = append(feedback, feedbackChannel{slot, media, transceiver.Sender()})
		}
	}
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if hub := room.mix.captions; hub != nil && dc.Label() == captionLabel && dc.Protocol() == "" {
			hub.bind(peer, dc)
		} else {
			dc.OnOpen(func() { _ = dc.Close() })
		}
	})
	pc.OnTrack(func(track *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		if media, ok := inbound[receiver]; ok {
			room.publish(peer, media, pc, track)
		}
	})
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			n.remove(room, peer)
		case webrtc.PeerConnectionStateConnected:
			for lane := range lanes {
				if room.stageSize > meetingmedia.StageSize || lane != peer.slot {
					room.requestForLane(peer, lane, cameraMedia)
					room.requestForLane(peer, lane, screenMedia)
				}
			}
		}
	})
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return "", meetingmedia.ErrInvalid
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil || len(pc.GetTransceivers()) != transceiverCount(room.stageSize, peer.slot, peer.windows) {
		return "", meetingmedia.ErrInvalid
	}
	ready := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		return "", err
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-ready:
	}
	local := pc.LocalDescription()
	if local == nil || !strings.Contains(local.SDP, "a=candidate:") {
		return "", meetingmedia.ErrUnavailable
	}
	var link *gomonPeer
	if n.gomon != nil {
		link, err = room.joinGomon(ctx, peer, peer.slot, nil, func() { n.remove(room, peer) })
		if err != nil {
			return "", err
		}
		defer func() {
			if !keep {
				room.closeGomon(link)
			}
		}()
	}
	n.mu.Lock()
	// Gathering can outlive a generation handover. Never publish or expose
	// a connection authorized by a superseded coordinator.
	if n.generations[room.id].commandGeneration != g {
		n.mu.Unlock()
		return "", meetingmedia.ErrGeneration
	}
	if n.ctx.Err() != nil || room.peers[peer.id] != peer || !time.Now().Before(peer.expires) {
		n.mu.Unlock()
		return "", meetingmedia.ErrNotFound
	}
	peer.pc, peer.receives, peer.cameraFormats = pc, receives, formats
	peer.link = link
	peer.ready.Store(true)
	peer.expires = time.Now().Add(peerLease)
	room.updateRoutes()
	n.mu.Unlock()
	keep = true
	for _, control := range feedback {
		go room.receiveFeedback(peer, control)
	}
	return local.SDP, nil
}

func transceiverCount(stageSize, slot, windows int) int {
	if windows > 0 {
		return mediaCount + windows + 2 // publications, cameras, audio mix and screen
	}
	bundles := meetingmedia.ReceiveCount(stageSize, slot)
	if slot >= 0 {
		bundles++
	}
	return bundles * mediaCount
}

func validOffer(wire string, slot, stageSize, windows int) bool {
	if !meetingmedia.ValidVideoWindows(stageSize, windows) || windows != 0 && slot < 0 {
		return false
	}
	var offer sdp.SessionDescription
	if len(wire) == 0 || len(wire) > meetingmedia.MaxOfferSize || offer.UnmarshalString(wire) != nil ||
		len(offer.MediaDescriptions) < transceiverCount(stageSize, slot, windows) || len(offer.MediaDescriptions) > transceiverCount(stageSize, slot, windows)+1 {
		return false
	}
	seen := make(map[string]bool)
	for i, medium := range offer.MediaDescriptions {
		mid, _ := medium.Attribute("mid")
		if i == transceiverCount(stageSize, slot, windows) {
			// Optional final, bundled WebRTC caption data channel. It has no RTP slot.
			m := medium.MediaName
			port, _ := medium.Attribute("sctp-port")
			if mid == "" || seen[mid] || m.Media != "application" || strings.Join(m.Protos, "/") != "UDP/DTLS/SCTP" || len(m.Formats) != 1 || m.Formats[0] != "webrtc-datachannel" || port != "5000" {
				return false
			}
			seen[mid] = true
			continue
		}
		direction := "recvonly"
		if slot >= 0 && i < mediaCount {
			direction = "sendonly"
		}
		directions := 0
		for _, attribute := range medium.Attributes {
			switch attribute.Key {
			case "sendonly", "recvonly", "sendrecv", "inactive":
				if attribute.Key != direction {
					return false
				}
				directions++
			}
		}
		_, simulcast := medium.Attribute("simulcast")
		_, rid := medium.Attribute("rid")
		kind := mediaKinds[i%mediaCount]
		if windows > 0 && i >= 2*mediaCount {
			kind = webrtc.RTPCodecTypeVideo
		}
		if mid == "" || seen[mid] || medium.MediaName.Media != kind.String() ||
			directions != 1 || simulcast || rid {
			return false
		}
		seen[mid] = true
	}
	for _, attribute := range offer.Attributes {
		group := strings.Fields(attribute.Value)
		if attribute.Key == "group" && len(group) == len(seen)+1 && group[0] == "BUNDLE" {
			for _, mid := range group[1:] {
				if !seen[mid] {
					return false
				}
				delete(seen, mid)
			}
			return true
		}
	}
	return false
}

func (r *conference) publish(peer *peer, media int, pc *webrtc.PeerConnection, track *webrtc.TrackRemote) {
	source := &publishedTrack{version: r.version.Add(1), pc: pc, track: track}
	if !peer.publishes[media].CompareAndSwap(nil, source) {
		return
	}
	defer peer.publishes[media].CompareAndSwap(source, nil)
	if media != audioMedia {
		source.requestKeyframe()
	}
	buf := make([]byte, maxRTPSize)
	var packet rtp.Packet
	var requested time.Time
	for {
		n, _, err := track.Read(buf)
		if err != nil {
			return
		}
		if packet.Unmarshal(buf[:n]) != nil || len(packet.Payload) == 0 {
			continue
		}
		routes := r.routes.Load()
		if routes.stages[peer.slot] != peer {
			return
		}
		// The archive, bridges, screens and ordinary subscribers use VP8.
		// Never feed H.26x bytes to any of those consumers. Request a
		// change at the publisher over this connection's authenticated RTCP.
		if media != audioMedia && !strings.EqualFold(track.Codec().MimeType, webrtc.MimeTypeVP8) {
			hevc := packet.PayloadType == rtc.HEVCPT && peer.cameraFormats.HEVC && strings.EqualFold(track.Codec().MimeType, webrtc.MimeTypeH265)
			avc := packet.PayloadType == rtc.CameraPT && peer.cameraFormats.AVC && strings.EqualFold(track.Codec().MimeType, webrtc.MimeTypeH264)
			if media != cameraMedia || (!hevc && !avc) {
				continue
			}
			if r.requiresVP8(routes, hevc) {
				if time.Since(requested) >= 250*time.Millisecond {
					requested = time.Now()
					_ = pc.WriteRTCP([]rtcp.Packet{&rtcp.ApplicationDefined{SSRC: uint32(track.SSRC()), Name: rtc.RequestVP8}, &rtcp.PictureLossIndication{MediaSSRC: uint32(track.SSRC())}})
				}
			}
			// Existing compatible listeners keep their picture until the
			// VP8 keyframe arrives. Other writers reject unsupported payloads.
			r.forwardCodec(routes, peer.slot, media, source.version, &packet, true)
			continue
		}
		if len(routes.bridges) > 0 {
			// Only the local WebRTC read loop can export media. Never
			// re-export an already relayed packet to another SFU.
			r.sendBridge(routes, peer, media, source.version, buf[:n])
		}
		r.deliver(routes, peer, media, source.version, &packet)
		// The webinar cascade does not carry channel masks. Only main-floor
		// audio may reach the audience or its caption engine.
		if len(routes.links) > 0 && (media != audioMedia || peer.channels.Load().Effective().Send&1 != 0) {
			frame := encodeFrame(peer.slot, media, source.version, buf[:n])
			for _, link := range routes.links {
				select {
				case link.packets <- frame:
				default:
					r.dropped.Add(1)
				}
			}
		}
	}
}

func (r *conference) deliver(routes *routeTable, source *peer, media int, version uint64, packet *rtp.Packet) {
	if media == audioMedia {
		r.ingestAudio(source, packet)
	}
	r.recordRTP(source.id, source.slot, media, version, packet)
	if r.gomon != nil {
		if source.remote != nil {
			r.importPacket(source, source.slot, media, version, packet)
		} else if !source.link.write(media, packet) {
			r.dropped.Add(1)
		}
		return
	}
	r.forward(routes, source.slot, media, version, packet)
}

func (r *conference) forward(routes *routeTable, slot, media int, version uint64, packet *rtp.Packet) {
	r.forwardCodec(routes, slot, media, version, packet, false)
}

func (r *conference) requiresVP8(routes *routeTable, hevc bool) bool {
	missing := routes.missingCamera.AVC
	if hevc {
		missing = routes.missingCamera.HEVC
	}
	if missing || len(routes.bridges) > 0 || len(routes.links) > 0 || r.upstream != "" {
		return true
	}
	job := r.recording.current.Load()
	return job != nil && job.state() == "recording"
}

func (r *conference) forwardCodec(routes *routeTable, slot, media int, version uint64, packet *rtp.Packet, native bool) {
	var send uint16 = 1
	if media == audioMedia && routes.stages[slot] != nil {
		send = routes.stages[slot].channels.Load().Effective().Send
		if send == 0 {
			return
		}
	}
	if r.stageSize > meetingmedia.StageSize {
		if list := r.listeners[slot].Load(); list != nil {
			for _, s := range *list {
				if media == audioMedia && (s.target.windows > 0 || s.target.channels.Load().Effective().Listen&send == 0) {
					continue // only the mixer can write the shared audio track
				}
				if out := s.target.receives[s.lane][media]; out != nil {
					out.forwardCodec(s, version, packet, media, native)
				}
			}
		}
		return
	}
	for _, target := range routes.peers {
		if media == audioMedia && target.channels.Load().Effective().Listen&send == 0 {
			continue
		}
		if out := target.receives[slot][media]; out != nil {
			out.forwardCodec(nil, version, packet, media, native)
		}
	}
}

func (r *conference) receiveFeedback(p *peer, channel feedbackChannel) {
	for {
		packets, _, err := channel.sender.ReadRTCP()
		if err != nil {
			return
		}
		if channel.media == audioMedia {
			continue
		}
		for _, packet := range packets {
			switch packet.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				r.requestForLane(p, channel.lane, channel.media)
			}
		}
	}
}

func (r *conference) requestKeyframe(slot, media int) {
	if owner := r.routes.Load().stages[slot]; owner != nil {
		if owner.remote != nil {
			owner.remote.requestKeyframe(slot, media)
		} else if source := owner.publishes[media].Load(); source != nil {
			source.requestKeyframe()
		}
	} else if r.upstream != "" {
		now := time.Now().UnixNano()
		recent := &r.lastRequest[slot][media]
		before := recent.Load()
		if now-before > int64(400*time.Millisecond) && recent.CompareAndSwap(before, now) {
			select {
			case r.keyframes <- meetingmedia.Keyframe{Slot: slot, Medium: media}:
			default:
			}
		}
	}
}

func (t *outboundTrack) forward(binding *subscription, version uint64, packet *rtp.Packet, media int) {
	t.forwardCodec(binding, version, packet, media, false)
}

func (t *outboundTrack) forwardCodec(binding *subscription, version uint64, packet *rtp.Packet, media int, native bool) {
	writer := t.local
	if native {
		writer = t.camera.Writer(packet.PayloadType)
		if writer == nil {
			return
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	// A packet may have read the previous list immediately before a switch.
	// A newly selected publisher can have an older version than the last.
	if binding != nil && binding.target.selection.Load().at(binding.lane) != binding {
		return
	}
	if binding == t.binding && version < t.version {
		return
	}
	if binding != t.binding || version != t.version {
		if t.version != 0 {
			step := uint32(3000)
			if media == audioMedia {
				step = 960
			}
			t.seqOffset = t.lastSeq + 1 - packet.SequenceNumber
			t.tsOffset = t.lastTS + step - packet.Timestamp
		}
		t.binding, t.version = binding, version
		t.lastSeq = packet.SequenceNumber + t.seqOffset
		t.lastTS = packet.Timestamp + t.tsOffset
	}
	out := *packet
	// Header extensions from the publisher belong to the incoming transport.
	out.Header.Extension, out.Header.Extensions, out.Header.CSRC = false, nil, nil
	out.Header.Padding, out.Header.PaddingSize = false, 0
	out.PaddingSize = 0
	out.SequenceNumber += t.seqOffset
	out.Timestamp += t.tsOffset
	if int16(out.SequenceNumber-t.lastSeq) > 0 {
		t.lastSeq = out.SequenceNumber
	}
	if int32(out.Timestamp-t.lastTS) > 0 {
		t.lastTS = out.Timestamp
	}
	_ = writer.WriteRTP(&out)
}

func (t *publishedTrack) requestKeyframe() {
	t.keyframeMu.Lock()
	if time.Since(t.lastKeyframe) < 250*time.Millisecond {
		t.keyframeMu.Unlock()
		return
	}
	t.lastKeyframe = time.Now()
	t.keyframeMu.Unlock()
	_ = t.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(t.track.SSRC())}})
}
