// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/google/uuid"
	"github.com/tayga/tms/internal/gatewayctl"
)

// Early SDP offers must keep the original UDP ports through the answer.
// Only the exact trunk IP and negotiated RTP port are admitted.
type fixedRTP struct {
	*net.UDPConn
	peer netip.AddrPort
}

func (c *fixedRTP) Read(b []byte) (int, error) {
	for {
		n, addr, e := c.ReadFromUDPAddrPort(b)
		if e != nil || addr == c.peer {
			return n, e
		}
	}
}
func (c *fixedRTP) Write(b []byte) (int, error) { return c.WriteToUDPAddrPort(b, c.peer) }
func (c *fixedRTP) RemoteAddr() net.Addr        { return net.UDPAddrFromAddrPort(c.peer) }

func (s *Server) outgoing(parent context.Context, client *sipgo.Client, call gatewayctl.Call, connected func()) error {
	route, ok := s.line(call.Number)
	if !ok {
		return errControl
	}
	h323 := s.control != nil && s.control.Protocol == "h323"
	if h323 && (!route.Video || !s.canTranscode()) {
		return errOffer
	}
	line, release, ok := s.reserve(route)
	if !ok {
		return errControl
	}
	defer release()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	ip := s.listen.Addr()
	local := net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0))
	audio, err := net.ListenUDP("udp4", local)
	if err != nil {
		return err
	}
	defer audio.Close()
	speech := s.speech
	types, attrs := speech.offer()
	offer := fmt.Sprintf("v=0\r\no=- %d 1 IN IP4 %s\r\ns=Tayga\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP %s\r\na=rtpmap:0 PCMU/8000\r\na=rtpmap:8 PCMA/8000\r\n%sa=sendrecv\r\n", time.Now().UnixNano(), ip, ip, audio.LocalAddr().(*net.UDPAddr).Port, types, attrs)
	var video *net.UDPConn
	if line.Video {
		video, err = net.ListenUDP("udp4", local)
		if err != nil {
			return err
		}
		defer video.Close()
		formats, params := "96", "a=rtpmap:96 VP8/90000\r\n"
		if s.canTranscode() {
			formats += " 97"
			params += "a=rtpmap:97 H264/90000\r\na=fmtp:97 packetization-mode=1;profile-level-id=42e01f\r\n"
		}
		if h323 {
			formats = "97 98 99"
			params = strings.TrimPrefix(params, "a=rtpmap:96 VP8/90000\r\n") +
				"a=rtpmap:98 H264/90000\r\na=fmtp:98 packetization-mode=1;profile-level-id=64001f\r\n" +
				"a=rtpmap:99 H265/90000\r\na=fmtp:99 profile-id=1;level-id=93;tier-flag=0\r\n"
		}
		offer += fmt.Sprintf("m=video %d RTP/AVP %s\r\n%sa=sendrecv\r\n", video.LocalAddr().(*net.UDPAddr).Port, formats, params)
	}
	user, domain, _ := strings.Cut(call.Target, "@")
	dest := sip.Uri{Scheme: "sip", User: user, Host: domain}
	me := sip.Uri{Scheme: "sip", User: line.Number, Host: ip.String(), Port: int(s.listen.Port())}
	req := sip.NewRequest(sip.INVITE, dest)
	from := &sip.FromHeader{Address: me, Params: sip.NewParams()}
	from.Params.Add("tag", uuid.NewString())
	req.AppendHeader(from)
	req.AppendHeader(&sip.ToHeader{Address: dest})
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetBody([]byte(offer))
	req.SetTransport("UDP")
	req.SetDestination(s.peer.String())
	ua := sipgo.DialogUA{Client: client, ContactHDR: sip.ContactHeader{Address: me}, RewriteContact: true}
	setup, stop := context.WithTimeout(ctx, 32*time.Second)
	defer stop()
	session, err := ua.WriteInvite(setup, req)
	if err != nil {
		return err
	}
	defer session.Close()
	if err = session.WaitAnswer(setup, sipgo.AnswerOptions{}); err != nil {
		return err
	}
	res := session.InviteResponse
	if res.Contact() == nil || res.To() == nil || res.CallID() == nil || res.GetHeader("Record-Route") != nil {
		return errOffer
	}
	tag, ok := res.To().Params.Get("tag")
	if !ok {
		return errOffer
	}
	mine, _ := from.Params.Get("tag")
	id := sip.DialogIDMake(res.CallID().Value(), mine, tag)
	var remote atomic.Bool
	s.mu.Lock()
	s.sessions[id] = &dialog{stop: func() { remote.Store(true); cancel() }}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.sessions, id); s.mu.Unlock() }()
	if err = session.Ack(setup); err != nil {
		return err
	}
	defer func() {
		if remote.Load() {
			return
		}
		bye, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		_ = session.Bye(bye)
	}()
	if h := res.GetHeader("Content-Type"); h == nil || !strings.EqualFold(strings.TrimSpace(strings.SplitN(h.Value(), ";", 2)[0]), "application/sdp") {
		return errOffer
	}
	media, err := s.negotiateSDP(res.Body(), line.Video)
	if err != nil {
		return err
	}
	defer media.close()
	if media.slides != nil || media.floor != nil || !speech.offered(media.audio) {
		return errOffer
	}
	v := media.video
	if h323 && (v == nil || !v.send || !v.receive) {
		return errOffer
	}
	if v != nil && !(!h323 && v.payload == 96 && v.codec == vp8Codec ||
		v.payload == 97 && v.codec == avcCodec && v.profile == "baseline" ||
		h323 && (v.payload == 98 && v.codec == avcCodec && v.profile == "high" || v.payload == 99 && v.codec == hevcCodec)) {
		return errOffer
	}
	for stream, conn := range map[*rtpStream]*net.UDPConn{media.audio: audio, media.video: video} {
		if stream != nil {
			target := stream.conn.RemoteAddr().(*net.UDPAddr).AddrPort()
			_ = stream.conn.Close()
			stream.conn = &fixedRTP{conn, target}
		}
	}
	select {
	case s.setups <- struct{}{}:
	case <-setup.Done():
		return setup.Err()
	}
	m, err := s.join(ctx, line, media)
	<-s.setups
	if err != nil {
		return err
	}
	defer m.leave()
	connected()
	err = m.bridge(ctx)
	if ctx.Err() != nil {
		return nil
	}
	return err
}
