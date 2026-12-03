package mediaserver

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"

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
	var engine webrtc.MediaEngine
	if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: opus, PayloadType: 111}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: vp8, PayloadType: 96}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	return webrtc.NewAPI(webrtc.WithMediaEngine(&engine), webrtc.WithSettingEngine(settings)), nil
}

type outboundTrack struct {
	local              *webrtc.TrackLocalStaticRTP
	mu                 sync.Mutex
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
	slot, media int
	sender      *webrtc.RTPSender
}

func (n *Node) negotiate(ctx context.Context, room *conference, peer *peer, offer string) (string, error) {
	pc, err := n.api.NewPeerConnection(webrtc.Configuration{BundlePolicy: webrtc.BundlePolicyMaxBundle})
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
	var receives [Capacity][mediaCount]*outboundTrack
	for slot := range room.stageSize {
		if slot == peer.slot {
			continue
		}
		for media := range mediaCount {
			codec := vp8
			if media == audioMedia {
				codec = opus
			}
			streamID := fmt.Sprintf("slot-%d", slot)
			local, err := webrtc.NewTrackLocalStaticRTP(codec, streamID+"-"+trackNames[media], streamID)
			if err != nil {
				return "", err
			}
			transceiver, err := pc.AddTransceiverFromTrack(local, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
			if err != nil {
				return "", err
			}
			receives[slot][media] = &outboundTrack{local: local}
			feedback = append(feedback, feedbackChannel{slot, media, transceiver.Sender()})
		}
	}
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
			for slot := range room.stageSize {
				if slot != peer.slot {
					room.requestKeyframe(slot, cameraMedia)
					room.requestKeyframe(slot, screenMedia)
				}
			}
		}
	})
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return "", meetingmedia.ErrInvalid
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil || len(pc.GetTransceivers()) != room.stageSize*mediaCount {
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
	n.mu.Lock()
	if n.ctx.Err() != nil || room.peers[peer.id] != peer || !time.Now().Before(peer.expires) {
		n.mu.Unlock()
		return "", meetingmedia.ErrNotFound
	}
	peer.pc, peer.receives = pc, receives
	peer.expires = time.Now().Add(peerLease)
	room.updateRoutes()
	n.mu.Unlock()
	keep = true
	for _, control := range feedback {
		go room.receiveFeedback(control)
	}
	return local.SDP, nil
}

func validOffer(wire string, slot, stageSize int) bool {
	var offer sdp.SessionDescription
	if len(wire) == 0 || len(wire) > meetingmedia.MaxOfferSize || offer.UnmarshalString(wire) != nil ||
		len(offer.MediaDescriptions) != stageSize*mediaCount {
		return false
	}
	seen := make(map[string]bool)
	for i, medium := range offer.MediaDescriptions {
		mid, _ := medium.Attribute("mid")
		direction := "recvonly"
		if slot >= 0 && i < mediaCount {
			direction = "sendonly"
		}
		_, expectedDirection := medium.Attribute(direction)
		_, simulcast := medium.Attribute("simulcast")
		_, rid := medium.Attribute("rid")
		if mid == "" || seen[mid] || medium.MediaName.Media != mediaKinds[i%mediaCount].String() ||
			!expectedDirection || simulcast || rid {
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
		r.forward(routes, peer.slot, media, source.version, &packet)
		if len(routes.links) > 0 {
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

func (r *conference) forward(routes *routeTable, slot, media int, version uint64, packet *rtp.Packet) {
	for _, target := range routes.peers {
		if out := target.receives[slot][media]; out != nil {
			out.forward(version, packet, media)
		}
	}
}

func (r *conference) receiveFeedback(channel feedbackChannel) {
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
				r.requestKeyframe(channel.slot, channel.media)
			}
		}
	}
}

func (r *conference) requestKeyframe(slot, media int) {
	if owner := r.routes.Load().stages[slot]; owner != nil {
		if source := owner.publishes[media].Load(); source != nil {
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

func (t *outboundTrack) forward(version uint64, packet *rtp.Packet, media int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if version < t.version {
		return
	}
	if version != t.version {
		if t.version != 0 {
			step := uint32(3000)
			if media == audioMedia {
				step = 960
			}
			t.seqOffset = t.lastSeq + 1 - packet.SequenceNumber
			t.tsOffset = t.lastTS + step - packet.Timestamp
		}
		t.version = version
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
	_ = t.local.WriteRTP(&out)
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
