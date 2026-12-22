package sipserver

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pion/sdp/v3"
	"github.com/pion/srtp/v3"
)

// Every call has an RTP/RTCP pair facing each peer. The shared range is
// bounded, and the OS arbitrates port allocation with other local processes.
type mediaPortPool struct {
	bind     netip.Addr
	min, max int
	mu       sync.Mutex
	next     int
}

type mediaPeer struct {
	ip       netip.Addr
	networks []netip.Prefix // empty for an office phone using its SIP source IP
}

type mediaRelay struct {
	ends [2]mediaEnd
	wg   sync.WaitGroup
}

type mediaEnd struct {
	advertise netip.Addr
	peer      mediaPeer
	streams   [2]mediaStream
	secure    bool
	tag       string
	localKey  string
	remoteKey string
}

type mediaStream struct {
	conn                 *net.UDPConn
	mu                   sync.Mutex
	signaled             netip.AddrPort
	latched              netip.AddrPort
	tap                  atomic.Pointer[rtpObserver]
	diagnostics          atomic.Pointer[mediaObservation]
	secure               bool
	inbound, outbound    *srtp.Context
	maxPackets, received uint64
}

type rtpObserver struct{ receive func([]byte) }

func (p *mediaPortPool) pair() ([2]*net.UDPConn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for port := p.min; port <= p.max-1; port += 2 {
		if p.next < p.min || p.next > p.max-1 {
			p.next = p.min
		}
		even := p.next
		p.next += 2
		a, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(p.bind, uint16(even))))
		if err != nil {
			continue
		}
		b, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(p.bind, uint16(even+1))))
		if err == nil {
			return [2]*net.UDPConn{a, b}, nil
		}
		a.Close()
	}
	return [2]*net.UDPConn{}, errors.New("SIP media port range exhausted")
}

func (p *mediaPortPool) relay(advertise [2]netip.Addr, peers [2]mediaPeer) (*mediaRelay, error) {
	r := &mediaRelay{}
	for i := range r.ends {
		pair, err := p.pair()
		if err != nil {
			r.close()
			return nil, err
		}
		r.ends[i].advertise, r.ends[i].peer = advertise[i], peers[i]
		for j, conn := range pair {
			r.ends[i].streams[j].conn = conn
		}
	}
	for i := range r.ends {
		for j := range r.ends[i].streams {
			r.startForward(i, j)
		}
	}
	return r, nil
}

func (r *mediaRelay) startForward(i, j int) {
	stream := &r.ends[i].streams[j]
	conn := stream.conn
	r.wg.Go(func() { stream.forward(conn, &r.ends[1-i].streams[j], j == 0) })
}

// The agent's ports must stay fixed while trying another provider. This
// is only called before receiving a customer SDP or accepting any media.
func (r *mediaRelay) switchCallbackPorts(pool *mediaPortPool) error {
	pair, err := pool.pair()
	if err != nil {
		return err
	}
	for j, conn := range pair {
		stream := &r.ends[1].streams[j]
		stream.mu.Lock()
		old := stream.conn
		stream.conn = conn
		stream.mu.Unlock()
		old.Close()
		r.startForward(1, j)
	}
	return nil
}

func (r *mediaRelay) close() {
	for i := range r.ends {
		for j := range r.ends[i].streams {
			if conn := r.ends[i].streams[j].conn; conn != nil {
				conn.Close()
			}
		}
	}
	r.wg.Wait()
}

func (m *mediaStream) forward(conn *net.UDPConn, other *mediaStream, rtp bool) {
	buf := make([]byte, 65536)
	minimum := 4
	if rtp {
		minimum = 12
	}
	for {
		n, source, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		if n < minimum || buf[0]>>6 != 2 {
			continue
		}
		packet, ok := m.read(source, buf[:n], rtp)
		if !ok {
			continue
		}
		if observation := m.diagnostics.Load(); observation != nil {
			observation.receive(packet, rtp)
		}
		if observer := m.tap.Load(); rtp && observer != nil {
			observer.receive(packet)
		}
		other.send(packet, rtp)
	}
}

func (m *mediaStream) read(source netip.AddrPort, packet []byte, rtp bool) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if source.Addr() != m.signaled.Addr() || (m.latched.IsValid() && source != m.latched) {
		return nil, false
	}
	if m.secure {
		if m.inbound == nil || (m.maxPackets > 0 && m.received >= m.maxPackets) {
			return nil, false
		}
		var err error
		if rtp {
			packet, err = m.inbound.DecryptRTP(nil, packet, nil)
		} else {
			packet, err = m.inbound.DecryptRTCP(nil, packet, nil)
		}
		if err != nil {
			return nil, false
		}
		m.received++
	}
	m.latched = source
	return packet, true
}

func (m *mediaStream) send(packet []byte, rtp bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dest := m.latched
	if !dest.IsValid() {
		dest = m.signaled
	}
	if !dest.IsValid() {
		return
	}
	if m.secure {
		if m.outbound == nil {
			return
		}
		var err error
		if rtp {
			packet, err = m.outbound.EncryptRTP(nil, packet, nil)
		} else {
			packet, err = m.outbound.EncryptRTCP(nil, packet, nil)
		}
		if err != nil {
			return
		}
	}
	_, _ = m.conn.WriteToUDPAddrPort(packet, dest)
}

func (m *mediaStream) setRemote(addr netip.AddrPort) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.signaled != addr {
		m.signaled = addr
		m.latched = netip.AddrPort{}
	}
}

func (p mediaPeer) remoteIP(advertised netip.Addr) (netip.Addr, bool) {
	if len(p.networks) == 0 {
		// A phone behind NAT may advertise its private address. Learn its
		// translated UDP port from the first packet received from its SIP IP.
		return p.ip, p.ip.Is4()
	}
	for _, network := range p.networks {
		if network.Contains(advertised) {
			return advertised, advertised.Is4() && (advertised.IsGlobalUnicast() || advertised.IsLoopback())
		}
	}
	return netip.Addr{}, false
}

type relayOffer struct {
	session sdp.SessionDescription
	audio   *sdp.MediaDescription
	remote  [2]netip.AddrPort
}

// Read and validate addresses before committing an offer to a media stream.
func (r *mediaRelay) readOffer(body []byte, peer mediaPeer) (relayOffer, error) {
	var offer relayOffer
	session := &offer.session
	if err := session.Unmarshal(body); err != nil {
		return relayOffer{}, err
	}
	audio, err := trunkAudio(session)
	if err != nil {
		return relayOffer{}, err
	}
	offer.audio = audio
	connection := audio.ConnectionInformation
	if connection == nil {
		connection = session.ConnectionInformation
	}
	if connection == nil || connection.NetworkType != "IN" || connection.AddressType != "IP4" || connection.Address == nil {
		return relayOffer{}, errors.New("IPv4 audio connection required")
	}
	advertised, err := netip.ParseAddr(connection.Address.Address)
	ip, allowed := peer.remoteIP(advertised)
	if err != nil || !allowed {
		return relayOffer{}, errors.New("invalid or unexpected RTP address")
	}
	rtp := audio.MediaName.Port.Value
	rtcp := rtp + 1
	if value, exists := audio.Attribute("rtcp"); exists {
		port, _, _ := strings.Cut(value, " ")
		rtcp, err = strconv.Atoi(port)
		if err != nil || rtcp < 1 || rtcp > 65535 {
			return relayOffer{}, errors.New("invalid RTCP port")
		}
	}
	ports := [2]int{rtp, rtcp}
	for i, port := range ports {
		for j := range r.ends {
			end := &r.ends[j]
			for k := range end.streams {
				local := end.streams[k].conn.LocalAddr().(*net.UDPAddr).AddrPort()
				if int(local.Port()) == port && (ip == local.Addr() || ip == end.advertise) {
					return relayOffer{}, errors.New("RTP target points to the relay")
				}
			}
		}
		offer.remote[i] = netip.AddrPortFrom(ip, uint16(port))
	}
	return offer, nil
}

func (e *mediaEnd) applyOffer(offer relayOffer) error {
	if err := e.acceptSDP(offer.audio, offer.session.Attributes); err != nil {
		return err
	}
	for i, remote := range offer.remote {
		e.streams[i].setRemote(remote)
	}
	return nil
}

// rewrite learns the sender's media target and advertises the receiver-facing
// sockets. Payload types and negotiated codec attributes pass through intact.
func (r *mediaRelay) rewrite(sender int, body []byte) ([]byte, error) {
	source, target := &r.ends[sender], &r.ends[1-sender]
	offer, err := r.readOffer(body, source.peer)
	if err != nil {
		return nil, err
	}
	if err := source.applyOffer(offer); err != nil {
		return nil, err
	}
	session, audio := &offer.session, offer.audio
	profile, security := target.securitySDP()
	if target.secure && security == "" {
		return nil, errors.New("SRTP setup failed")
	}
	for _, media := range session.MediaDescriptions {
		media.ConnectionInformation = nil
		media.Attributes = transportIndependent(media.Attributes)
	}
	session.Attributes = transportIndependent(session.Attributes)
	session.ConnectionInformation = &sdp.ConnectionInformation{NetworkType: "IN", AddressType: "IP4", Address: &sdp.Address{Address: target.advertise.String()}}
	session.Origin.NetworkType, session.Origin.AddressType, session.Origin.UnicastAddress = "IN", "IP4", target.advertise.String()
	audio.MediaName.Port.Value = target.streams[0].conn.LocalAddr().(*net.UDPAddr).Port
	audio.MediaName.Protos = strings.Split(profile, "/")
	if security != "" {
		audio.WithValueAttribute("crypto", security)
	}
	return session.Marshal()
}

func trunkAudio(session *sdp.SessionDescription) (*sdp.MediaDescription, error) {
	var audio *sdp.MediaDescription
	for _, media := range session.MediaDescriptions {
		port := media.MediaName.Port
		if port.Value == 0 {
			continue
		}
		_, muxOnly := media.Attribute("rtcp-mux-only")
		profile := strings.Join(media.MediaName.Protos, "/")
		if audio != nil || media.MediaName.Media != "audio" || (profile != "RTP/AVP" && profile != "RTP/SAVP") ||
			port.Range != nil || port.Value < 1 || port.Value >= 65535 || muxOnly || media.EncryptionKey != nil || session.EncryptionKey != nil {
			return nil, errors.New("one RTP/AVP or RTP/SAVP audio stream required")
		}
		audio = media
	}
	if audio == nil {
		return nil, errors.New("active audio stream required")
	}
	return audio, nil
}

func transportIndependent(attributes []sdp.Attribute) []sdp.Attribute {
	valid := attributes[:0]
	for _, attr := range attributes {
		switch attr.Key {
		case "rtcp", "rtcp-mux", "rtcp-rsize", "candidate", "remote-candidates", "end-of-candidates", "crypto", "fingerprint", "setup", "group", "mid":
			continue
		}
		if !strings.HasPrefix(attr.Key, "ice-") {
			valid = append(valid, attr)
		}
	}
	return valid
}
