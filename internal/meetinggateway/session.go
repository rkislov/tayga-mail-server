// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/rtc"
)

type admission struct {
	Session string `json:"session"`
	Slot    int    `json:"slot"`
	Room    struct {
		ID    string `json:"id"`
		Stage int    `json:"stage_size"`
	} `json:"room"`
	ICE       []webrtc.ICEServer `json:"ice_servers"`
	Watermark string             `json:"watermark"`
}

type meeting struct {
	lastVideo           atomic.Int64 // last complete inbound camera picture
	dual                *rtc.CameraTrack
	requireVP8          atomic.Bool
	server              *Server
	route               Route
	trunk               *trunkMedia
	path                string
	admission           admission
	pc                  *webrtc.PeerConnection
	mic, camera, screen *webrtc.TrackLocalStaticRTP
	active              atomic.Bool
	mixer               voiceMixer
	video, slides       cameraOutput
	selected, presenter int
}

func (m *meeting) request(ctx context.Context, method, path string, body, out any) error {
	token, err := m.route.token()
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if body != nil {
		if err = json.NewEncoder(&buf).Encode(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, m.server.origin+"/api/v1/vks/sfu/"+path, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := m.server.http.Do(req)
	if err != nil {
		return errors.New("meeting API unreachable")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("meeting API status %d", res.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(out)
}

func (s *Server) join(parent context.Context, route Route, trunk *trunkMedia) (*meeting, error) {
	m := &meeting{server: s, route: route, trunk: trunk, selected: -1, presenter: -1}
	m.video.slot.Store(-1)
	m.slides.slot.Store(-1)
	ctx, cancel := context.WithTimeout(parent, 24*time.Second)
	defer cancel()
	if err := m.request(ctx, http.MethodPost, route.Room+"/join", nil, &m.admission); err != nil {
		return nil, err
	}
	a := m.admission
	if a.Room.ID != route.Room || !meetingmedia.ArchiveID(a.Session) {
		return nil, errors.New("invalid meeting admission")
	}
	m.path = route.Room + "/participants/" + a.Session
	ready := false
	defer func() {
		if !ready {
			m.leave()
		}
	}()
	if a.Room.Stage < 1 || a.Room.Stage > meetingmedia.MaxStageSize || a.Slot < 0 || a.Slot >= a.Room.Stage {
		return nil, errors.New("gateway needs a publishing seat")
	}
	if a.Watermark != "" && (trunk.video != nil || trunk.slides != nil) {
		return nil, errors.New("video disabled for rooms requiring watermarks")
	}
	if err := m.connect(ctx); err != nil {
		return nil, err
	}
	ready = true
	return m, nil
}

func (m *meeting) leave() {
	m.active.Store(false)
	if m.pc != nil {
		_ = m.pc.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.request(ctx, http.MethodDelete, m.path, nil, nil)
}

func (m *meeting) cameraFormats() rtc.CameraSet {
	v := m.trunk.video
	if m.server.forceVideoTranscode || v == nil || m.trunk.hd == nil || len(v.parameterSets) > 0 {
		return rtc.CameraSet{}
	}
	avc, hevc := v.baselineAVC, v.codec == hevcCodec
	if (avc || hevc) && (m.server.pool == nil || m.server.pool.directH26x) {
		// Different H.26x formats can be translated on the receiving leg.
		return rtc.CameraSet{AVC: true, HEVC: true}
	}
	return rtc.CameraSet{AVC: avc, HEVC: hevc}
}

func (m *meeting) connect(ctx context.Context) error {
	a := m.admission
	opus := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1"}
	vp8 := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000, RTCPFeedback: []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}}
	var engine webrtc.MediaEngine
	if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: opus, PayloadType: 111}, webrtc.RTPCodecTypeAudio); err != nil {
		return err
	}
	if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: vp8, PayloadType: 96}, webrtc.RTPCodecTypeVideo); err != nil {
		return err
	}
	formats := m.cameraFormats()
	dual := formats.AVC || formats.HEVC
	if dual {
		m.video.changed = make(chan struct{}, 1)
		if err := formats.Register(&engine, vp8.RTCPFeedback); err != nil {
			return err
		}
	}
	var se webrtc.SettingEngine
	origin, _ := url.Parse(m.server.origin)
	se.SetIncludeLoopbackCandidate(origin.Hostname() == "127.0.0.1" || origin.Hostname() == "localhost")
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	api := webrtc.NewAPI(webrtc.WithMediaEngine(&engine), webrtc.WithSettingEngine(se))
	pc, err := api.NewPeerConnection(webrtc.Configuration{ICEServers: a.ICE, BundlePolicy: webrtc.BundlePolicyMaxBundle})
	if err != nil {
		return err
	}
	m.pc = pc
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if track.Kind() == webrtc.RTPCodecTypeAudio {
			m.readVoice(track)
			return
		}
		if m.trunk.video != nil && m.trunk.video.send && strings.HasSuffix(track.ID(), "-camera") {
			m.readCamera(track, &m.video, m.trunk.video)
			return
		}
		if m.trunk.slides != nil && strings.HasSuffix(track.ID(), "-screen") {
			m.readCamera(track, &m.slides, m.trunk.slides)
			return
		}
		for {
			if _, _, err := track.ReadRTP(); err != nil {
				return
			}
		}
	})
	for i, name := range []string{"audio", "camera", "screen"} {
		codec := vp8
		if i == 0 {
			codec = opus
		}
		track, e := webrtc.NewTrackLocalStaticRTP(codec, name, "gateway")
		if e != nil {
			return e
		}
		if i == 0 {
			m.mic = track
		} else if i == 1 {
			m.camera = track
		} else {
			m.screen = track
		}
		var send webrtc.TrackLocal = track
		if dual && i == 1 {
			m.dual, e = formats.Track(track)
			if e != nil {
				return e
			}
			send = m.dual
		}
		sender, e := pc.AddTransceiverFromTrack(send, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
		if e != nil {
			return e
		}
		rtpSender := sender.Sender()
		go func() {
			for {
				packets, _, err := rtpSender.ReadRTCP()
				if err != nil {
					return
				}
				if dual && i == 1 {
					for _, p := range packets {
						if cmd, ok := p.(*rtcp.ApplicationDefined); ok && cmd.Name == rtc.RequestVP8 {
							m.requireVP8.Store(true)
						}
					}
				}
			}
		}()
	}
	windows := 0
	if a.Room.Stage > meetingmedia.StageSize {
		windows = meetingmedia.SubscriptionSize
	}
	for slot := range meetingmedia.ReceiveCount(a.Room.Stage, a.Slot) {
		for i, kind := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeAudio, webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeVideo} {
			if windows != 0 && slot > 0 && i != 1 {
				continue
			}
			if _, err = pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
				return err
			}
		}
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return err
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(offer); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-gathered:
	case <-time.After(5 * time.Second):
	}
	var answer struct{ SDP string }
	wire := pc.LocalDescription().SDP
	if dual {
		wire = strings.Replace(wire, "\r\nm=", "\r\n"+formats.Attributes()+"m=", 1)
	}
	if err = m.request(ctx, http.MethodPost, m.path+"/offer", map[string]any{"sdp": wire, "video_windows": windows}, &answer); err != nil {
		return err
	}
	if err = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.SDP}); err != nil {
		return err
	}
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		switch pc.ConnectionState() {
		case webrtc.PeerConnectionStateConnected:
			return nil
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			return errors.New("WebRTC negotiation failed")
		}
	}
}

func (m *meeting) poll(ctx context.Context) error {
	video := m.trunk.video != nil || m.trunk.slides != nil
	pending := video && m.admission.Room.Stage > meetingmedia.StageSize
	lastSpeaker, lastPresenter := m.selected, m.presenter
	if err := m.syncMedia(ctx); err != nil {
		return err
	}
	// The first response identifies the sources. Commit a new subscription
	// immediately, without waiting a whole heartbeat or spinning on changes.
	if pending && (lastSpeaker != m.selected || lastPresenter != m.presenter) {
		return m.syncMedia(ctx)
	}
	return nil
}

func (m *meeting) syncMedia(ctx context.Context) error {
	payload := map[string]any{"mic": true, "camera": m.trunk.video != nil && m.trunk.video.receive}
	large := m.admission.Room.Stage > meetingmedia.StageSize
	if large {
		// The SFU sends the screen of the first subscribed slot. Speaker
		// and presenter may be different people.
		slots := []int{}
		if m.presenter >= 0 {
			slots = append(slots, m.presenter)
		}
		if m.selected >= 0 && m.selected != m.presenter {
			slots = append(slots, m.selected)
		}
		payload["subscriptions"] = slots
	}
	var state struct {
		Reconnect    bool
		Active       string `json:"active_speaker"`
		Participants []struct {
			Slot           int
			ID             string
			Camera, Screen bool
		}
	}
	if err := m.request(ctx, http.MethodPost, m.path+"/state", payload, &state); err != nil {
		return err
	}
	if state.Reconnect || m.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
		return errors.New("meeting media unavailable")
	}
	if m.trunk.video == nil && m.trunk.slides == nil {
		return nil
	}
	next, presenter := -1, -1
	active := false
	for _, p := range state.Participants {
		if p.Slot < 0 || p.Slot == m.admission.Slot || p.Slot >= m.admission.Room.Stage {
			continue
		}
		if m.trunk.slides != nil && p.Screen && (presenter < 0 || p.Slot == m.presenter) {
			presenter = p.Slot
		}
		if m.trunk.video != nil && m.trunk.video.send && p.Camera && !active {
			if next < 0 || p.Slot == m.selected || p.ID == state.Active {
				next = p.Slot
			}
			active = p.ID == state.Active
		}
	}
	if m.trunk.floor != nil {
		m.trunk.floor.update(presenter >= 0)
	}
	changed := next != m.selected || presenter != m.presenter
	m.selected, m.presenter = next, presenter
	if large {
		if changed { // Never forward a lane with the previous subscription.
			m.video.selectSlot(-1)
			m.slides.selectSlot(-1)
			return nil
		}
		if next >= 0 {
			if presenter >= 0 && presenter != next {
				next = 1
			} else {
				next = 0
			}
		}
		if presenter >= 0 {
			presenter = 0
		}
	}
	m.video.selectSlot(next)
	m.slides.selectSlot(presenter)
	return nil
}

func (m *meeting) bridge(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 2*time.Hour)
	defer cancel()
	if err := m.poll(ctx); err != nil {
		return err
	}
	m.active.Store(true)
	defer m.active.Store(false)
	// Video failure must not tear down the voice dialog.
	videoDone := func(err error) {
		if err != nil && ctx.Err() == nil {
			log.Printf("video stopped, keeping audio active: %v", err)
		}
	}
	done := make(chan error, 2)
	go func() { done <- m.publishVoice(ctx) }()
	go func() { done <- m.playVoice(ctx) }()
	if m.trunk.floor != nil {
		go m.trunk.floor.serve(ctx)
	}
	var encoders sync.WaitGroup
	defer func() { cancel(); encoders.Wait() }()
	if v := m.trunk.video; v != nil && v.receive {
		if v.incoming != nil {
			encoders.Go(func() { videoDone(m.runCamera(ctx, v.incoming)) })
		}
		go func() { videoDone(m.publishCamera(ctx)) }()
	}
	for _, stream := range []*rtpStream{m.trunk.video, m.trunk.slides} {
		if stream != nil && stream.outgoing != nil {
			encoders.Go(func() {
				if stream == m.trunk.video && m.dual != nil {
					videoDone(m.runCameraOutput(ctx, stream))
				} else {
					videoDone(stream.outgoing.run(ctx, func(p *rtp.Packet) error { return m.sendVideo(stream, p) }))
				}
			})
		}
	}
	interval := time.Second
	// Audio-only calls do not need per-second camera selection. Keep the
	// heartbeat well inside the service's 30-second membership lease.
	if m.trunk.video == nil && m.trunk.slides == nil {
		interval = 2500 * time.Millisecond
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-done:
			return err
		case <-tick.C:
			if err := m.poll(ctx); err != nil {
				return err
			}
		}
	}
}
