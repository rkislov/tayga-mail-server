package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

const vks = api + "vks/"
const nativeSFU = "tayga_sfu"

var roomID = regexp.MustCompile("^tms-[a-f0-9]{32}$")
var unsupported = errors.New("Для видеовстреч нужен сервер ВКС Тайги")

type meeting struct {
	Room, Title, Provider string
	Webinar               bool
	OwnerID               string    `json:"owner_id"`
	Created               time.Time `json:"created_at"`
}
type directory struct {
	Meetings []meeting
	Provider string
}
type participant struct {
	Slot                int
	Name, ID            string
	Mic, Camera, Screen bool
}
type meetingState struct {
	design             *meetingDesign
	catalog, tiles     []participant
	CanRecord          bool   `json:"can_record"`
	Recording          bool   `json:"recording"`
	RecordingAutomatic bool   `json:"recording_automatic"`
	RecordingSpeech    bool   `json:"recording_speech"`
	RecordingPart      int    `json:"recording_part"`
	RecordingID        string `json:"recording_id"`
	RecordingStatus    string `json:"recording_status"`
	ActiveSpeaker      string `json:"active_speaker"`
	layout             int
	Participants       []participant
	Room               struct{ Participants int }
	Reconnect          bool               `json:"reconnect"`
	Servers            []webrtc.ICEServer `json:"ice_servers"`
	page, pages        int
}
type admission struct {
	CaptionChannel bool `json:"caption_channel"`
	Session        string
	Slot           int
	Room           struct {
		Stage   int `json:"stage_size"`
		ID      string
		Webinar bool
	}
	Servers   []webrtc.ICEServer `json:"ice_servers"`
	Watermark string
}
type conference struct {
	cc                    liveCaptions
	design                atomic.Pointer[meetingDesign]
	recordCommand         atomic.Pointer[recordCommand]
	quality               cameraQuality
	pinned                atomic.Int32 // grid focus, local display slot + 1
	layout                atomic.Int32
	pollNow               chan struct{}
	admitted              admission
	page                  atomic.Int32
	switching             atomic.Bool
	resume                atomic.Pointer[meetingState]
	selected              []participant // owned by the polling goroutine
	pc                    *webrtc.PeerConnection
	c                     *client
	path                  string
	slot                  int
	mic, camera, keyframe atomic.Bool
	tracks                [3]*webrtc.TrackLocalStaticSample
	frames                frameBuffer
	audio                 mixer
	watermark             string
}

func (c *client) meetings() (directory, error) {
	var list directory
	// The VKS API uses Cache-Control: no-store. Never persist its responses.
	raw, err := c.authorized("GET", vks+"meetings", nil)
	if err != nil {
		return list, err
	}
	if err = json.Unmarshal(raw, &list); err == nil && list.Provider != nativeSFU {
		return list, unsupported
	}
	return list, err
}

func (c *client) createMeeting(title string, addresses []string) (meeting, error) {
	return c.createMeetingWithWebinar(title, addresses, false)
}

func (c *client) createMeetingWithWebinar(title string, addresses []string, webinar bool) (meeting, error) {
	var item meeting
	if webinar && len(addresses) > 5 {
		return item, errors.New("На вебинар можно пригласить до пяти докладчиков")
	}
	if title = strings.TrimSpace(title); title == "" || len(title) > 240 || len(addresses) > 499 {
		return item, errors.New("Укажите название до 240 байт и до 499 приглашённых")
	}
	err := c.call("POST", vks+"meetings", map[string]any{"title": title, "participants": addresses, "webinar": webinar}, &item)
	if err == statusError(400) {
		err = errors.New("Проверьте название и адреса участников вашего домена")
	}
	if err == nil && (item.Provider != nativeSFU || item.Webinar != webinar) {
		return item, unsupported
	}
	return item, err
}

// The three local publications precede remote tracks. Large rooms use
// one common audio mix and one screen alongside the camera lanes.
func (m *conference) peer(a admission) error {
	if a.Room.Stage < 1 || a.Room.Stage > 500 || a.Slot < -1 || a.Slot >= a.Room.Stage || a.Room.Stage > 20 && a.Slot < 0 {
		return errors.New("Сервер вернул неверную конфигурацию встречи")
	}
	m.slot, m.admitted, m.pollNow = a.Slot, a, make(chan struct{}, 1)
	opus := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1"}
	vp8 := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000, RTCPFeedback: []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}}
	var engine webrtc.MediaEngine
	if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: opus, PayloadType: 111}, webrtc.RTPCodecTypeAudio); err != nil {
		return err
	}
	if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: vp8, PayloadType: 96}, webrtc.RTPCodecTypeVideo); err != nil {
		return err
	}
	var settings webrtc.SettingEngine
	settings.SetIncludeLoopbackCandidate(strings.HasPrefix(m.c.Origin, "http://127.0.0.1:"))
	api := webrtc.NewAPI(webrtc.WithMediaEngine(&engine), webrtc.WithSettingEngine(settings))
	pc, err := api.NewPeerConnection(webrtc.Configuration{ICEServers: a.Servers, BundlePolicy: webrtc.BundlePolicyMaxBundle})
	if err != nil {
		return err
	}
	m.pc = pc
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		var slot int
		if _, e := fmt.Sscanf(track.StreamID(), "slot-%d", &slot); e != nil || slot < 0 || slot >= a.Room.Stage {
			return
		}
		if a.Room.Stage > 20 {
			if slot >= meetingWindows {
				return
			}
			if track.Kind() == webrtc.RTPCodecTypeAudio {
				m.audio.receive(track, 0)
				return
			}
			slot = m.displaySlot(slot)
		}
		if track.Kind() == webrtc.RTPCodecTypeAudio {
			m.audio.receive(track, slot)
			return
		}
		m.receiveVideo(track, stream{slot, strings.HasSuffix(track.ID(), "-screen")})
	})
	if a.Slot >= 0 {
		for i, name := range []string{"audio", "camera", "screen"} {
			codec := vp8
			if i == 0 {
				codec = opus
			}
			track, err := webrtc.NewTrackLocalStaticSample(codec, name, "local")
			if err != nil {
				return err
			}
			m.tracks[i] = track
			trans, err := pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
			if err != nil {
				return err
			}
			go m.drainFeedback(trans.Sender(), i == 1)
		}
	}
	count := a.Room.Stage
	if count > 20 {
		count = meetingWindows
	}
	for slot := range count {
		if a.Room.Stage <= 20 && slot == a.Slot {
			continue
		}
		for i, kind := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeAudio, webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeVideo} {
			if a.Room.Stage > 20 && slot > 0 && i != 1 {
				continue
			}
			if _, err := pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *conference) drainFeedback(sender *webrtc.RTPSender, camera bool) {
	var feedback cameraReports
	for {
		packets, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		if !camera {
			continue
		}
		for _, p := range packets {
			switch v := p.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				m.keyframe.Store(true)
			case *rtcp.ReceiverReport:
				if enc := sender.GetParameters().Encodings; len(enc) == 1 && m.camera.Load() {
					feedback.observe(&m.quality, uint32(enc[0].SSRC), v)
				}
			}
		}
	}
}

func (c *client) connect(ctx context.Context, room string) (*conference, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !roomID.MatchString(room) {
		return nil, errors.New("Неверный код встречи")
	}
	var check meeting
	if err := c.callContext(ctx, "POST", vks+"join/"+room, nil, &check); err != nil {
		return nil, err
	}
	if check.Provider != nativeSFU || check.Room != room {
		return nil, unsupported
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	base := vks + "sfu/" + room
	var a admission
	if err := c.callContext(ctx, "POST", base+"/join", nil, &a); err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(a.Session); err != nil || len(a.Session) != 36 || a.Room.ID != room {
		return nil, errors.New("Неверная сессия ВКС")
	}
	path := base + "/participants/" + a.Session
	m, err := c.openMedia(ctx, path, a)
	if err != nil {
		(&conference{c: c, path: path}).close()
	}
	return m, err
}

func (c *client) openMedia(ctx context.Context, path string, a admission) (*conference, error) {
	m := &conference{c: c, path: path, watermark: a.Watermark}
	ready := false
	defer func() {
		if !ready && m.pc != nil {
			_ = m.pc.Close()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := m.peer(a); err != nil {
		return nil, err
	}
	if a.CaptionChannel {
		m.cc.open(m.pc)
	}
	offer, err := m.pc.CreateOffer(nil)
	if err != nil {
		return nil, err
	}
	gathered := webrtc.GatheringCompletePromise(m.pc)
	if err = m.pc.SetLocalDescription(offer); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-gathered:
	case <-time.After(5 * time.Second):
	}
	var answer struct{ SDP string }
	request := map[string]any{"sdp": m.pc.LocalDescription().SDP}
	if a.Room.Stage > 20 {
		request["video_windows"] = meetingWindows
	}
	if err = c.callContext(ctx, "POST", m.path+"/offer", request, &answer); err != nil {
		return nil, err
	}
	if err = m.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.SDP}); err != nil {
		return nil, err
	}
	timeout := time.After(18 * time.Second)
	tick := time.NewTicker(60 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout:
			return nil, errors.New("Не удалось установить медиасоединение")
		case <-tick.C:
			switch m.pc.ConnectionState() {
			case webrtc.PeerConnectionStateConnected:
				ready = true
				return m, nil
			case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
				return nil, errors.New("Медиасервер недоступен")
			}
		}
	}
}

var lostMedia = errors.New("Связь с медиасервером потеряна")

// Only installed once the peer is connected. Stop capture on transport loss
// even while a state request is stalled or the UI thread is busy.
func (m *conference) monitor(parent context.Context) (context.Context, context.CancelCauseFunc) {
	ctx, stop := context.WithCancelCause(parent)
	changed := func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateClosed, webrtc.PeerConnectionStateDisconnected, webrtc.PeerConnectionStateFailed:
			stop(lostMedia)
		}
	}
	m.pc.OnConnectionStateChange(changed)
	changed(m.pc.ConnectionState())
	return ctx, stop
}

func (m *conference) state() (meetingState, error) {
	return m.pollState(m.c.ctx)
}

func (m *conference) pollState(parent context.Context) (meetingState, error) {
	return m.syncMeeting(parent, false)
}
func (m *conference) close() {
	m.mic.Store(false)
	m.camera.Store(false)
	if m.pc != nil {
		_ = m.pc.Close()
	}
	// A lock also cancels the account context. Only permit a short, best-effort
	// DELETE with the existing access token, without refreshing the session.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.c.auth.Lock()
	token := m.c.Tokens.Access
	m.c.auth.Unlock()
	_, _ = m.c.requestContext(ctx, "DELETE", m.path, nil, token)
}
