package sipserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/rtc"
	"github.com/zaf/g711"
)

type webRTC struct {
	api   *webrtc.API
	close func() error
}

func openWebRTC(cfg config.SIPWebRTCConfig) (*webRTC, error) {
	var codecs webrtc.MediaEngine
	if err := codecs.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: webCodec, PayloadType: 0}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	settings, closeUDP, err := rtc.ListenUDP(cfg.Listen, cfg.PublicIP)
	if err != nil {
		return nil, fmt.Errorf("webrtc listen: %w", err)
	}
	return &webRTC{api: webrtc.NewAPI(webrtc.WithMediaEngine(&codecs), webrtc.WithSettingEngine(settings)), close: closeUDP}, nil
}

var webCodec = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypePCMU, ClockRate: 8000, Channels: 1}

type sipAudio struct {
	address netip.AddrPort
	payload uint8
}

func readSIPAudio(body []byte) (sipAudio, error) {
	var session sdp.SessionDescription
	if err := session.Unmarshal(body); err != nil {
		return sipAudio{}, err
	}
	audio, err := trunkAudio(&session)
	if err != nil {
		return sipAudio{}, err
	}
	connection := audio.ConnectionInformation
	if connection == nil {
		connection = session.ConnectionInformation
	}
	if connection == nil || connection.Address == nil {
		return sipAudio{}, errors.New("SIP audio address missing")
	}
	ip, err := netip.ParseAddr(connection.Address.Address)
	if err != nil || !ip.Is4() || !(ip.IsGlobalUnicast() || ip.IsLoopback()) {
		return sipAudio{}, errors.New("invalid SIP audio address")
	}
	for _, format := range audio.MediaName.Formats {
		switch format {
		case "0":
			return sipAudio{netip.AddrPortFrom(ip, uint16(audio.MediaName.Port.Value)), 0}, nil
		case "8":
			return sipAudio{netip.AddrPortFrom(ip, uint16(audio.MediaName.Port.Value)), 8}, nil
		}
	}
	return sipAudio{}, errors.New("SIP peer requires a codec other than G.711")
}

type webMedia struct {
	pc     *webrtc.PeerConnection
	conn   *net.UDPConn
	target atomic.Pointer[sipAudio]
}

func (w *webRTC) answer(ctx context.Context, bind netip.Addr, offer string, failed func()) (*webMedia, string, error) {
	if len(offer) == 0 || len(offer) > 64<<10 || !strings.Contains(offer, "\nm=audio ") {
		return nil, "", ErrWebRequest
	}
	pc, err := w.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, "", err
	}
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(bind, 0)))
	if err != nil {
		pc.Close()
		return nil, "", err
	}
	m := &webMedia{pc: pc, conn: conn}
	answer, err := m.negotiate(ctx, offer, failed)
	if err != nil {
		m.close()
		return nil, "", err
	}
	return m, answer, nil
}

func (m *webMedia) negotiate(ctx context.Context, offer string, failed func()) (string, error) {
	track, err := webrtc.NewTrackLocalStaticRTP(webCodec, "audio", "tayga")
	if err != nil {
		return "", err
	}
	sender, err := m.pc.AddTrack(track)
	if err != nil {
		return "", err
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()
	m.pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) { m.toSIP(remote) })
	m.pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed {
			failed()
		}
	})
	if err = m.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return "", ErrWebRequest
	}
	answer, err := m.pc.CreateAnswer(nil)
	if err != nil {
		return "", ErrWebRequest
	}
	ready := webrtc.GatheringCompletePromise(m.pc)
	if err = m.pc.SetLocalDescription(answer); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-ready:
	}
	if !strings.Contains(m.pc.LocalDescription().SDP, "\na=candidate:") {
		return "", errors.New("no WebRTC ICE candidate")
	}
	go m.fromSIP(track)
	return m.pc.LocalDescription().SDP, nil
}

func (m *webMedia) close() { m.conn.Close(); m.pc.Close() }

func (m *webMedia) offer(formats string) []byte {
	addr := m.conn.LocalAddr().(*net.UDPAddr).AddrPort()
	return []byte(fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=Tayga\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP %s\r\na=sendrecv\r\n", addr.Addr(), addr.Addr(), addr.Port(), formats))
}

func (m *webMedia) toSIP(track *webrtc.TrackRemote) {
	for {
		pkt, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		if target := m.target.Load(); target != nil {
			pkt.Header.Extension = false
			pkt.PayloadType = target.payload
			if target.payload == 8 {
				pkt.Payload = g711.Ulaw2Alaw(pkt.Payload)
			}
			if wire, err := pkt.Marshal(); err == nil {
				_, _ = m.conn.WriteToUDPAddrPort(wire, target.address)
			}
		}
	}
}

// Pion keeps one outbound SSRC for this WebRTC track, even when a REFER
// replaces its SIP sender. Map the new sender's random sequence and clock
// onto that stream so the SRTP receiver does not discard it as old audio.
// Keep relative timing and packet reordering within each leg.
type webAudioClock struct {
	source               netip.AddrPort
	ssrc                 uint32
	sequence, offset     uint16
	nextTime, timeOffset uint32
}

func (c *webAudioClock) translate(source netip.AddrPort, p *rtp.Packet) {
	changed := source != c.source || p.SSRC != c.ssrc
	if changed && c.source.IsValid() {
		c.offset = c.sequence + 1 - p.SequenceNumber
		c.timeOffset = c.nextTime - p.Timestamp
		p.Marker = true
	}
	p.SequenceNumber += c.offset
	p.Timestamp += c.timeOffset
	if changed || int16(p.SequenceNumber-c.sequence) > 0 {
		c.source = source
		c.ssrc = p.SSRC
		c.sequence = p.SequenceNumber
		// One byte per sample for both G.711 codecs.
		c.nextTime = p.Timestamp + uint32(len(p.Payload))
	}
}

func (m *webMedia) fromSIP(track *webrtc.TrackLocalStaticRTP) {
	var clock webAudioClock
	buf := make([]byte, 2048)
	for {
		n, source, err := m.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		target := m.target.Load()
		if target == nil || target.address != source {
			continue
		}
		var pkt rtp.Packet
		if pkt.Unmarshal(buf[:n]) != nil || pkt.PayloadType != target.payload {
			continue
		}
		pkt.Header.Extension = false
		if pkt.PayloadType == 8 {
			pkt.Payload = g711.Alaw2Ulaw(pkt.Payload)
		}
		clock.translate(source, &pkt)
		_ = track.WriteRTP(&pkt)
	}
}
