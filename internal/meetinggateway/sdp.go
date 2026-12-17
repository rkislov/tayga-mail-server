// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pion/sdp/v3"
)

const (
	vp8Codec  = "VP8/90000"
	avcCodec  = "H264/90000"
	hevcCodec = "H265/90000"
)

type rtpStream struct {
	baselineAVC        bool
	speech             *speechFormat
	conn               net.Conn
	payload            uint8
	codec              string
	receive, send      bool // directions as seen by the gateway
	profile            string
	parameterSets      []byte
	incoming, outgoing *videoEncoder
}

type trunkMedia struct {
	audio, video, slides *rtpStream
	floor                *floorServer
	answer               []byte
	reserved, hd         chan struct{}
}

func (m *trunkMedia) close() {
	for _, s := range []*rtpStream{m.audio, m.video, m.slides} {
		if s != nil {
			_ = s.conn.Close()
		}
	}
	if m.floor != nil {
		_ = m.floor.listener.Close()
	}
	if m.hd != nil {
		<-m.hd
		m.hd = nil
	}
	if m.reserved != nil {
		<-m.reserved
		m.reserved = nil
	}
}

var errVideoBusy = errors.New("no available HD port")

var errOffer = errors.New("incompatible SIP offer")

func (s *Server) trustedAddress(offer *sdp.SessionDescription, m *sdp.MediaDescription) bool {
	dest := m.ConnectionInformation
	if dest == nil {
		dest = offer.ConnectionInformation
	}
	return dest != nil && dest.NetworkType == "IN" && dest.AddressType == "IP4" && dest.Address != nil && dest.Address.Address == s.peer.Addr().String() && dest.Address.TTL == nil && dest.Address.Range == nil
}

func (s *Server) negotiateSDP(data []byte, video bool) (*trunkMedia, error) {
	return s.negotiate(data, video, s.speech)
}
func (s *Server) negotiate(data []byte, video bool, speech *speechEngine) (*trunkMedia, error) {
	var offer sdp.SessionDescription
	if len(data) > 16384 || offer.Unmarshal(data) != nil || len(offer.MediaDescriptions) > 4 {
		return nil, errOffer
	}
	media := &trunkMedia{}
	ok := false
	defer func() {
		if !ok {
			media.close()
		}
	}()
	ip := s.listen.Addr()
	var answer strings.Builder
	fmt.Fprintf(&answer, "v=0\r\no=- %d 1 IN IP4 %s\r\ns=Tayga\r\nc=IN IP4 %s\r\nt=0 0\r\n", time.Now().UnixNano(), ip, ip)
	var control *sdp.MediaDescription
	lines := make([]string, len(offer.MediaDescriptions))
	used := make(map[int]bool)
	label := "2"
	for i, m := range offer.MediaDescriptions {
		md := m.MediaName
		if len(md.Formats) == 0 || len(md.Protos) == 0 {
			return nil, errOffer
		}
		kind := md.Media
		// Preserve the index of even a rejected stream in the SDP answer.
		lines[i] = fmt.Sprintf("m=%s 0 %s %s\r\n", kind, strings.Join(md.Protos, "/"), md.Formats[0])
		if kind == "application" {
			if control != nil {
				return nil, errOffer
			}
			control = m
			continue
		}
		if kind != "audio" && kind != "video" {
			return nil, errOffer
		}
		content, _ := m.Attribute("content")
		slides := kind == "video" && strings.EqualFold(content, "slides")
		if md.Port.Value == 0 || kind == "video" && (!video || slides && media.slides != nil || !slides && media.video != nil) || kind == "audio" && media.audio != nil {
			continue
		}
		stream, fmtp := selectCodec(m, video && s.canTranscode(), speech)
		if stream == nil {
			continue
		}
		for _, k := range []string{"inactive", "crypto", "ice-ufrag"} {
			if _, has := offer.Attribute(k); has {
				return nil, errOffer
			}
			if _, has := m.Attribute(k); has {
				return nil, errOffer
			}
		}
		_, onlySend := m.Attribute("sendonly")
		_, onlyReceive := m.Attribute("recvonly")
		_, sendAll := offer.Attribute("sendonly")
		_, receiveAll := offer.Attribute("recvonly")
		if sendAll || receiveAll || onlySend && onlyReceive || kind == "audio" && (onlySend || onlyReceive) {
			return nil, errOffer
		}
		if slides && onlySend {
			continue
		}
		if stream.codec == avcCodec || stream.codec == hevcCodec {
			if media.reserved == nil {
				select {
				case s.transcodes <- struct{}{}:
					media.reserved = s.transcodes
				default:
					stream, fmtp = selectCodec(m, false, nil)
					if stream == nil && s.hdPorts != nil {
						return nil, errVideoBusy
					}
					if stream == nil {
						continue
					}
				}
			}
		}
		stream.receive, stream.send = !onlyReceive && !slides, !onlySend
		if md.Port.Value < 1024 || md.Port.Value > 65535 || md.Port.Range != nil || uint16(md.Port.Value) == s.peer.Port() || uint16(md.Port.Value) == s.listen.Port() || used[md.Port.Value] || !s.trustedAddress(&offer, m) {
			return nil, errOffer
		}
		used[md.Port.Value] = true
		addr := netip.AddrPortFrom(s.peer.Addr(), uint16(md.Port.Value))
		conn, err := net.DialUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)), net.UDPAddrFromAddrPort(addr))
		if err != nil {
			return nil, err
		}
		if kind == "video" {
			_ = conn.SetReadBuffer(1 << 20)
		}
		stream.conn = conn
		var line strings.Builder
		pt := stream.payload
		fmt.Fprintf(&line, "m=%s %d RTP/AVP %d\r\n", kind, conn.LocalAddr().(*net.UDPAddr).Port, pt)
		if kind == "audio" {
			media.audio = stream
			ptime := 20
			if stream.speech != nil {
				ptime = max(ptime, stream.speech.ms)
			}
			fmt.Fprintf(&line, "a=rtpmap:%d %s\r\n", pt, stream.codec)
			if fmtp != "" {
				fmt.Fprintf(&line, "a=fmtp:%d %s\r\n", pt, fmtp)
			}
			fmt.Fprintf(&line, "a=ptime:%d\r\na=sendrecv\r\n", ptime)
		} else {
			if slides {
				media.slides = stream
			} else {
				media.video = stream
			}
			rate := 350
			if s.hdPorts != nil {
				rate = 2048
				if media.hd == nil {
					select {
					case s.hdPorts <- struct{}{}:
						media.hd = s.hdPorts
					default:
						return nil, errVideoBusy
					}
				}
			}
			fmt.Fprintf(&line, "b=AS:%d\r\na=rtpmap:%d %s\r\n", rate, pt, stream.codec)
			if fmtp != "" {
				fmt.Fprintf(&line, "a=fmtp:%d %s\r\n", pt, fmtp)
			}
			if slides {
				if v, exists := m.Attribute("label"); exists {
					value, e := strconv.ParseUint(v, 10, 31)
					if e != nil || value == 0 {
						return nil, errOffer
					}
					label = strconv.Itoa(int(value))
				}
				fmt.Fprintf(&line, "a=content:slides\r\na=label:%s\r\n", label)
			}
			if stream.codec != vp8Codec {
				if stream.send {
					stream.outgoing = newVideoEncoder(s.ffmpeg, vp8Codec, stream.codec, stream.profile, nil)
					stream.outgoing.hd = media.hd != nil
					stream.outgoing.pool = s.pool
					stream.outgoing.priority = &s.priority
				}
				if stream.receive {
					stream.incoming = newVideoEncoder(s.ffmpeg, stream.codec, vp8Codec, "", stream.parameterSets)
					stream.incoming.hd = media.hd != nil
					stream.incoming.pool = s.pool
					stream.incoming.priority = &s.priority
				}
			}
			switch {
			case !stream.receive:
				line.WriteString("a=sendonly\r\n")
			case !stream.send:
				line.WriteString("a=recvonly\r\n")
			default:
				line.WriteString("a=sendrecv\r\n")
			}
		}
		lines[i] = line.String()
	}
	if media.audio == nil {
		return nil, errOffer
	}
	if control != nil && media.slides != nil {
		if !s.trustedAddress(&offer, control) {
			return nil, errOffer
		}
		floor, err := newFloorServer(ip, s.peer.Addr(), control)
		if err != nil {
			return nil, err
		}
		media.floor = floor
		lines[slices.Index(offer.MediaDescriptions, control)] = floor.sdp(label)
	}
	for _, line := range lines {
		answer.WriteString(line)
	}
	media.answer = []byte(answer.String())
	ok = true
	return media, nil
}

func selectCodec(m *sdp.MediaDescription, convert bool, speech *speechEngine) (*rtpStream, string) {
	if !slices.Equal(m.MediaName.Protos, []string{"RTP", "AVP"}) {
		return nil, ""
	}
	for _, v := range m.MediaName.Formats {
		pt, e := strconv.ParseUint(v, 10, 7)
		if e != nil || strconv.Itoa(int(pt)) != v {
			continue
		}
		stream := &rtpStream{payload: uint8(pt)}
		if m.MediaName.Media == "audio" {
			switch pt {
			case 0:
				stream.codec = "PCMU/8000"
			case 8:
				stream.codec = "PCMA/8000"
			case 4:
				stream.codec = "G723/8000"
			case 9:
				stream.codec = "G722/8000"
			case 18:
				stream.codec = "G729/8000"
			default:
				if pt < 96 || speech == nil {
					continue
				}
			}
		} else if pt < 96 {
			continue
		}
		bad := false
		params := map[string]string{}
		for _, a := range m.Attributes {
			if a.Key != "rtpmap" && a.Key != "fmtp" {
				continue
			}
			f := strings.Fields(a.Value)
			if len(f) < 1 || f[0] != v {
				continue
			}
			if a.Key == "fmtp" {
				for _, pair := range strings.Split(strings.TrimSpace(strings.TrimPrefix(a.Value, v)), ";") {
					k, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
					k = strings.ToLower(strings.TrimSpace(k))
					if _, dup := params[k]; dup || !ok {
						bad = true
					}
					params[k] = strings.TrimSpace(value)
				}
				continue
			}
			if len(f) != 2 {
				bad = true
				continue
			}
			name := strings.ToUpper(f[1])
			if m.MediaName.Media == "audio" {
				name = strings.TrimSuffix(name, "/1")
			}
			if stream.codec != "" && name != stream.codec {
				bad = true
			}
			stream.codec = name
		}
		if bad || stream.codec == "" {
			continue
		}
		if m.MediaName.Media == "audio" {
			if chosen, fmtp := speech.selectAudio(stream, params); chosen != nil {
				return chosen, fmtp
			}
			continue
		}
		if stream.codec == vp8Codec {
			return stream, ""
		}
		if !convert {
			continue
		}
		switch stream.codec {
		case avcCodec:
			if params["packetization-mode"] != "1" {
				continue
			}
			profile := strings.ToLower(params["profile-level-id"])
			if profile == "" {
				profile = "42e01f"
			}
			parsed, e := hex.DecodeString(profile)
			if e != nil || len(parsed) != 3 || parsed[2] < 31 {
				continue
			}
			switch parsed[0] {
			case 0x42:
				stream.profile = "baseline"
				stream.baselineAVC = parsed[1]&0x40 != 0
			case 0x64:
				stream.profile = "high"
			default:
				continue
			}
			if !stream.addParameters(params["sprop-parameter-sets"]) {
				continue
			}
			return stream, "packetization-mode=1;profile-level-id=" + profile[:4] + "1f"
		case hevcCodec:
			if !slices.Contains([]string{"", "1"}, params["profile-id"]) || !slices.Contains([]string{"", "0"}, params["sprop-max-don-diff"]) {
				continue
			}
			if v, exists := params["level-id"]; exists {
				if n, e := strconv.Atoi(v); e != nil || n < 93 {
					continue
				}
			}
			if !stream.addParameters(params["sprop-vps"], params["sprop-sps"], params["sprop-pps"]) {
				continue
			}
			return stream, "profile-id=1;level-id=93;tier-flag=0"
		}
	}
	return nil, ""
}

func (s *rtpStream) addParameters(sets ...string) bool {
	for _, set := range sets {
		if set == "" {
			continue
		}
		for _, b := range strings.Split(set, ",") {
			nalu, e := base64.StdEncoding.DecodeString(b)
			if e != nil || len(nalu) < 2 || len(nalu) > 4096 {
				return false
			}
			if s.codec == avcCodec {
				if kind := nalu[0] & 31; kind != 7 && kind != 8 {
					return false
				}
			} else if kind := (nalu[0] >> 1) & 63; kind < 32 || kind > 34 {
				return false
			}
			s.parameterSets = append(s.parameterSets, 0, 0, 0, 1)
			s.parameterSets = append(s.parameterSets, nalu...)
		}
	}
	return true
}
