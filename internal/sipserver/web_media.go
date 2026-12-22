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

	"github.com/gotranspile/g722"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/rtc"
	"github.com/zaf/g711"
)

type webRTC struct {
	api, wide *webrtc.API
	close     func() error
}

func openWebRTC(cfg config.SIPWebRTCConfig) (*webRTC, error) {
	var codecs webrtc.MediaEngine
	if err := codecs.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: webCodec, PayloadType: 0}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	var hd webrtc.MediaEngine
	if err := hd.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: wideCodec, PayloadType: 9}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	settings, closeUDP, err := rtc.ListenUDP(cfg.Listen, cfg.PublicIP)
	if err != nil {
		return nil, fmt.Errorf("webrtc listen: %w", err)
	}
	return &webRTC{wide: webrtc.NewAPI(webrtc.WithMediaEngine(&hd), webrtc.WithSettingEngine(settings)), api: webrtc.NewAPI(webrtc.WithMediaEngine(&codecs), webrtc.WithSettingEngine(settings)), close: closeUDP}, nil
}

// RFC 3551 uses an 8 kHz RTP timestamp clock for 16 kHz G.722 audio.
var wideCodec = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeG722, ClockRate: 8000, Channels: 1}
var webCodec = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypePCMU, ClockRate: 8000, Channels: 1}

type sipAudio struct {
	address netip.AddrPort
	payload uint8
}

func readSIPAudio(body []byte) (sipAudio, error) { return parsePhoneAudio(body, false) }
func parsePhoneAudio(body []byte, wide bool) (sipAudio, error) {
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
	// Shared prompts are stored at 8 kHz. Keep G.711 preference for queues
	// with legacy agents, while allowing wideband-only endpoints.
	hasG722 := false
	for _, format := range audio.MediaName.Formats {
		switch format {
		case "9":
			hasG722 = true
			if !wide {
				continue
			}
			return sipAudio{netip.AddrPortFrom(ip, uint16(audio.MediaName.Port.Value)), 9}, nil
		case "0":
			return sipAudio{netip.AddrPortFrom(ip, uint16(audio.MediaName.Port.Value)), 0}, nil
		case "8":
			return sipAudio{netip.AddrPortFrom(ip, uint16(audio.MediaName.Port.Value)), 8}, nil
		}
	}
	if hasG722 {
		return sipAudio{netip.AddrPortFrom(ip, uint16(audio.MediaName.Port.Value)), 9}, nil
	}
	return sipAudio{}, errors.New("SIP peer requires a codec other than G.711 or G.722")
}

type webMedia struct {
	payload uint8
	pc      *webrtc.PeerConnection
	conn    *net.UDPConn
	target  atomic.Pointer[sipAudio]
}

func (w *webRTC) answer(ctx context.Context, bind netip.Addr, offer string, hd bool, failed func()) (*webMedia, string, error) {
	if len(offer) == 0 || len(offer) > 64<<10 || !strings.Contains(offer, "\nm=audio ") {
		return nil, "", ErrWebRequest
	}
	api, pt := w.api, uint8(0)
	var desc sdp.SessionDescription
	if err := desc.Unmarshal([]byte(offer)); err != nil {
		return nil, "", ErrWebRequest
	}
	for _, md := range desc.MediaDescriptions {
		if md.MediaName.Media != "audio" {
			continue
		}
		formats := " " + strings.Join(md.MediaName.Formats, " ") + " "
		if strings.Contains(formats, " 9 ") && (hd || !strings.Contains(formats, " 0 ")) {
			api, pt = w.wide, 9
		}
		break
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, "", err
	}
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(bind, 0)))
	if err != nil {
		pc.Close()
		return nil, "", err
	}
	m := &webMedia{payload: pt, pc: pc, conn: conn}
	answer, err := m.negotiate(ctx, offer, failed)
	if err != nil {
		m.close()
		return nil, "", err
	}
	return m, answer, nil
}

func (m *webMedia) negotiate(ctx context.Context, offer string, failed func()) (string, error) {
	codec := webCodec
	if m.payload == 9 {
		codec = wideCodec
	}
	track, err := webrtc.NewTrackLocalStaticRTP(codec, "audio", "tayga")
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
	if formats == "0 8" && m.payload == 9 {
		formats = "9 0 8"
	}
	addr := m.conn.LocalAddr().(*net.UDPAddr).AddrPort()
	return []byte(fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=Tayga\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP %s\r\na=sendrecv\r\n", addr.Addr(), addr.Addr(), addr.Port(), formats))
}

// Keep the codec predictor state independent per direction and per call.
// Narrowband conversion uses the codec's built-in 8 kHz mode. Equal codecs
// are forwarded without decoding or losing the upper half of the spectrum.
type phoneCodec struct {
	enc *g722.Encoder
	dec *g722.Decoder
}

func (c *phoneCodec) convert(p []byte, from, to uint8) []byte {
	if from == to {
		return p
	}
	if from == 9 {
		if c.dec == nil {
			c.dec = g722.NewDecoder(g722.Rate64000, g722.FlagSampleRate8000)
		}
		samples := make([]int16, len(p))
		n := c.dec.Decode(samples, p)
		b := make([]byte, n)
		for i, s := range samples[:n] {
			if to == 8 {
				b[i] = g711.EncodeAlawFrame(s)
			} else {
				b[i] = g711.EncodeUlawFrame(s)
			}
		}
		return b
	}
	if to == 9 {
		if c.enc == nil {
			c.enc = g722.NewEncoder(g722.Rate64000, g722.FlagSampleRate8000)
		}
		samples := make([]int16, len(p))
		for i, s := range p {
			if from == 8 {
				samples[i] = g711.DecodeAlawFrame(s)
			} else {
				samples[i] = g711.DecodeUlawFrame(s)
			}
		}
		b := make([]byte, len(p))
		return b[:c.enc.Encode(b, samples)]
	}
	if to == 8 {
		return g711.Ulaw2Alaw(p)
	}
	return g711.Alaw2Ulaw(p)
}

func (m *webMedia) toSIP(track *webrtc.TrackRemote) {
	var codec phoneCodec
	for {
		pkt, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		if target := m.target.Load(); target != nil {
			pkt.Header.Extension = false
			pkt.PayloadType = target.payload
			pkt.Payload = codec.convert(pkt.Payload, m.payload, target.payload)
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
		// One encoded byte per RTP tick for G.711 and 64 kbit/s G.722.
		c.nextTime = p.Timestamp + uint32(len(p.Payload))
	}
}

func (m *webMedia) fromSIP(track *webrtc.TrackLocalStaticRTP) {
	var codec phoneCodec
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
		if source != clock.source || pkt.SSRC != clock.ssrc {
			codec = phoneCodec{}
		}
		pkt.Payload = codec.convert(pkt.Payload, pkt.PayloadType, m.payload)
		pkt.PayloadType = m.payload
		clock.translate(source, &pkt)
		_ = track.WriteRTP(&pkt)
	}
}
