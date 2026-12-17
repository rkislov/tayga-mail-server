// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/zaf/g711"
	"golang.org/x/crypto/bcrypt"
)

// Negotiate the dynamic event payload on the same audio m-line. Do not
// interpret ordinary voice, SIP headers or a fixed payload number as a PIN.
func (s *Server) lobbyMedia(raw []byte) (*trunkMedia, uint8, error) {
	var offer sdp.SessionDescription
	if offer.Unmarshal(raw) != nil {
		return nil, 0, errOffer
	}
	var pt uint8
	audio := false
	for _, m := range offer.MediaDescriptions {
		if m.MediaName.Media != "audio" || m.MediaName.Port.Value == 0 {
			continue
		}
		if audio {
			return nil, 0, errOffer
		}
		audio = true
		for _, a := range m.Attributes {
			fields := strings.Fields(a.Value)
			if a.Key != "rtpmap" || len(fields) != 2 || !strings.EqualFold(fields[1], "telephone-event/8000") || !slices.Contains(m.MediaName.Formats, fields[0]) {
				continue
			}
			v, e := strconv.ParseUint(fields[0], 10, 7)
			if e != nil || v < 96 || pt != 0 {
				return nil, 0, errOffer
			}
			pt = uint8(v)
		}
	}
	if pt == 0 {
		return nil, 0, errOffer
	}
	media, err := s.negotiate(raw, false, nil) // the IVR generates G.711 prompts
	if err != nil {
		return nil, 0, err
	}
	line := fmt.Sprintf("RTP/AVP %d\r\n", media.audio.payload)
	events := fmt.Sprintf("RTP/AVP %d %d\r\na=rtpmap:%d telephone-event/8000\r\na=fmtp:%d 0-11\r\n", media.audio.payload, pt, pt, pt)
	lines := strings.Split(string(media.answer), "\r\n")
	for i, v := range lines {
		if strings.HasPrefix(v, "m=audio ") && !strings.HasPrefix(v, "m=audio 0 ") {
			lines[i] = strings.TrimSuffix(strings.Replace(v+"\r\n", line, events, 1), "\r\n")
		}
	}
	media.answer = []byte(strings.Join(lines, "\r\n"))
	return media, pt, nil
}

type keypad struct {
	pt          uint8
	started     bool
	ssrc, stamp uint32
}

func (d *keypad) read(wire []byte) byte {
	var p rtp.Packet
	if p.Unmarshal(wire) != nil || p.Version != 2 || p.PayloadType != d.pt || len(p.Payload) != 4 || p.Payload[1]&0xc0 != 0x80 || binary.BigEndian.Uint16(p.Payload[2:]) < 160 || p.Payload[0] > 11 {
		return 0
	}
	if d.started && (d.ssrc != p.SSRC || int32(p.Timestamp-d.stamp) <= 0) {
		return 0
	}
	d.started = true
	d.ssrc = p.SSRC
	d.stamp = p.Timestamp
	return "0123456789*#"[p.Payload[0]]
}
func (s *Server) pinLimit(failure bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for len(s.pinErrors) > 0 && now.Sub(s.pinErrors[0]) > time.Minute {
		s.pinErrors = s.pinErrors[1:]
	}
	if failure {
		s.pinErrors = append(s.pinErrors, now)
	}
	return len(s.pinErrors) >= 10
}
func (s *Server) inboundPIN(ctx context.Context, cancel context.CancelFunc, client *sipgo.Client, req *sip.Request, tx sip.ServerTransaction) {
	reject := func(code int, msg string) { _ = tx.Respond(sip.NewResponseFromRequest(req, code, msg, nil)) }
	if s.pinLimit(false) {
		reject(503, "Try later")
		return
	}
	select {
	case s.lobby <- struct{}{}:
	default:
		reject(486, "Busy Here")
		return
	}
	waiting := true
	defer func() {
		if waiting {
			<-s.lobby
		}
	}()
	media, pt, err := s.lobbyMedia(req.Body())
	if err != nil {
		reject(488, "RTP telephone-event required")
		return
	}
	defer media.close()
	res := sip.NewSDPResponseFromRequest(req, media.answer)
	res.AppendHeader(&sip.ContactHeader{Address: sip.Uri{Scheme: "sip", User: req.Recipient.User, Host: s.listen.Addr().String(), Port: int(s.listen.Port())}})
	id, err := sip.DialogIDFromResponse(res)
	if err != nil {
		reject(400, "Invalid dialog")
		return
	}
	d := &dialog{ack: make(chan struct{}, 1), stop: cancel, seq: req.CSeq().SeqNo}
	s.mu.Lock()
	s.sessions[id] = d
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.sessions, id); s.mu.Unlock() }()
	if !s.confirm(ctx, tx, res, d) {
		return
	}
	defer func() {
		if ctx.Err() == nil {
			s.hangup(ctx, client, req, res)
		}
	}()
	line, valid := s.collect(ctx, media.audio, pt, req.Recipient.User)
	if !valid || ctx.Err() != nil {
		return
	}
	<-s.lobby
	waiting = false
	line, release, free := s.reserve(line)
	if !free {
		return
	}
	defer release()
	select {
	case s.setups <- struct{}{}:
	case <-ctx.Done():
		return
	case <-time.After(4 * time.Second):
		return
	}
	room, err := s.join(ctx, line, media)
	<-s.setups
	if err != nil {
		return
	}
	defer room.leave()
	_ = room.bridge(ctx)
}
func (s *Server) collect(ctx context.Context, a *rtpStream, pt uint8, entry string) (Route, bool) {
	defer a.conn.SetReadDeadline(time.Time{})
	var raw [2048]byte
	keys := keypad{pt: pt}
	end := time.Now().Add(45 * time.Second)
	number, field := "", ""
	ssrc, seq, ts := rand.Uint32(), uint16(rand.Uint32()), rand.Uint32()
	prompt := func(hz float64) {
		for i := 0; i < 5; i++ {
			data := make([]byte, 160)
			for j := range data {
				sample := int16(5000 * math.Sin(2*math.Pi*hz*float64(160*i+j)/8000))
				if a.payload == 8 {
					data[j] = g711.EncodeAlawFrame(sample)
				} else {
					data[j] = g711.EncodeUlawFrame(sample)
				}
			}
			p := rtp.Packet{Header: rtp.Header{Version: 2, SSRC: ssrc, PayloadType: a.payload, SequenceNumber: seq, Timestamp: ts}, Payload: data}
			wire, _ := p.Marshal()
			_, _ = a.conn.Write(wire)
			seq++
			ts += 160
			time.Sleep(frameTime)
		}
	}
	prompt(440)
	for tries := 0; tries < 3 && ctx.Err() == nil && time.Now().Before(end); {
		_ = a.conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
		n, e := a.conn.Read(raw[:])
		if e != nil {
			if t, ok := e.(interface{ Timeout() bool }); ok && t.Timeout() {
				continue
			}
			break
		}
		k := keys.read(raw[:n])
		if k == 0 {
			continue
		}
		if k == '*' {
			number, field = "", ""
			prompt(440)
			continue
		}
		if k != '#' && len(field) < 15 {
			field += string(k)
			continue
		}
		if k == '#' && number == "" && field != "" {
			number, field = field, ""
			prompt(880)
			continue
		}
		p := s.control.current()
		r, ok := p.Find(number)
		if k == '#' && ok && p.Enabled && p.Entry == entry && r.Enabled && r.Protected && !s.pinLimit(false) && bcrypt.CompareHashAndPassword([]byte(r.Hash), []byte(field)) == nil {
			if s.control.current().Revision != p.Revision {
				return Route{}, false
			}
			line, valid := s.line(number)
			line.Video = false
			return line, valid && line.Room == r.Room
		}
		tries++
		if s.pinLimit(true) {
			break
		}
		number, field = "", ""
		prompt(220)
	}
	return Route{}, false
}
