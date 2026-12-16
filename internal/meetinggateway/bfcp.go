// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pion/sdp/v3"
)

// TCP/BFCP version 1 (RFC 8855 and 8856). One floor is owned by the room.
// The SIP client can monitor and receive it, but cannot take it over.
type floorServer struct {
	listener   *net.TCPListener
	peer       netip.Addr
	conference uint32
	user       uint16
	ready      atomic.Bool
	sharing    atomic.Bool
	changed    chan struct{}
}

func newFloorServer(ip, peer netip.Addr, m *sdp.MediaDescription) (*floorServer, error) {
	md := m.MediaName
	setup, _ := m.Attribute("setup")
	roles, _ := m.Attribute("floorctrl")
	connection, _ := m.Attribute("connection")
	versions, _ := m.Attribute("bfcpver")
	if !slices.Equal(md.Protos, []string{"TCP", "BFCP"}) || !slices.Equal(md.Formats, []string{"*"}) ||
		md.Port.Value <= 0 || md.Port.Value > 65535 || md.Port.Range != nil ||
		(setup != "active" && setup != "actpass") || (connection != "" && connection != "new") ||
		(roles != "" && !slices.Contains(strings.Fields(roles), "c-only")) ||
		(versions != "" && !slices.Contains(strings.Fields(versions), "1")) {
		return nil, errOffer
	}
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: ip.AsSlice()})
	if err != nil {
		return nil, err
	}
	var random [6]byte
	rand.Read(random[:])
	return &floorServer{listener: l, peer: peer, conference: binary.BigEndian.Uint32(random[:4]) | 1, user: binary.BigEndian.Uint16(random[4:]) | 1, changed: make(chan struct{}, 1)}, nil
}

func (s *floorServer) sdp(label string) string {
	return fmt.Sprintf("m=application %d TCP/BFCP *\r\na=setup:passive\r\na=connection:new\r\na=floorctrl:s-only\r\na=confid:%d\r\na=userid:%d\r\na=floorid:1 mstrm:%s\r\na=bfcpver:1\r\n", s.listener.Addr().(*net.TCPAddr).Port, s.conference, s.user, label)
}

func (s *floorServer) update(sharing bool) {
	if s.sharing.Swap(sharing) != sharing {
		select {
		case s.changed <- struct{}{}:
		default:
		}
	}
}

func (s *floorServer) serve(ctx context.Context) {
	stop := context.AfterFunc(ctx, func() { s.listener.Close() })
	defer stop()
	for ctx.Err() == nil {
		c, err := s.listener.AcceptTCP()
		if err != nil {
			return
		}
		if c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap() == s.peer {
			s.handle(ctx, c)
		}
		c.Close()
	}
}

const (
	floorRequest       = 1
	floorRequestStatus = 4
	floorQuery         = 7
	floorStatus        = 8
	hello              = 11
	helloAck           = 12
	floorError         = 13
	goodbye            = 16
	goodbyeAck         = 17
)

func floorAttr(kind byte, value ...byte) []byte {
	n := len(value) + 2
	data := make([]byte, (n+3)&^3)
	data[0], data[1] = kind<<1, byte(n)
	copy(data[2:], value)
	return data
}

func (s *floorServer) packet(kind byte, tx uint16, payload ...[]byte) []byte {
	b := make([]byte, 12)
	b[0], b[1] = 0x20, kind
	binary.BigEndian.PutUint32(b[4:], s.conference)
	binary.BigEndian.PutUint16(b[8:], tx)
	binary.BigEndian.PutUint16(b[10:], s.user)
	for _, attr := range payload {
		b = append(b, attr...)
	}
	binary.BigEndian.PutUint16(b[2:], uint16((len(b)-12)/4))
	return b
}

func floorInformation(request uint16, status byte) []byte {
	// Overall Request Status and Floor Request Status are grouped attributes.
	code := floorAttr(5, status, 0)
	overall := floorAttr(18, append([]byte{0, 1}, code...)...)
	single := floorAttr(17, append([]byte{0, 1}, code...)...)
	fields := binary.BigEndian.AppendUint16(nil, request)
	binary.BigEndian.PutUint16(overall[2:], request)
	fields = append(fields, overall...)
	fields = append(fields, single...)
	return floorAttr(15, fields...)
}

func (s *floorServer) status(tx uint16) []byte {
	attrs := [][]byte{floorAttr(2, 0, 1)}
	if s.sharing.Load() {
		attrs = append(attrs, floorInformation(1, 3))
	}
	return s.packet(floorStatus, tx, attrs...)
}

func readFloorPacket(r io.Reader) ([]byte, error) {
	var header [12]byte
	if _, e := io.ReadFull(r, header[:]); e != nil {
		return nil, e
	}
	size := 4 * int(binary.BigEndian.Uint16(header[2:]))
	if size > 4096 {
		return nil, errOffer
	}
	data := make([]byte, 12+size)
	copy(data, header[:])
	_, err := io.ReadFull(r, data[12:])
	return data, err
}

func (s *floorServer) handle(ctx context.Context, c *net.TCPConn) {
	defer s.ready.Store(false)
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	send := func(msg []byte) bool {
		c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_, err := c.Write(msg)
		return err == nil
	}
	// No stream is released before a Hello with the identifiers from this
	// invitation. A new TCP connection has to complete its own handshake.
	c.SetReadDeadline(time.Now().Add(8 * time.Second))
	subscribed := false
	for ctx.Err() == nil {
		if subscribed {
			select {
			case <-s.changed:
				if !send(s.status(0)) {
					return
				}
			default:
			}
		}
		// Peek on a short deadline for notifications, then bound the rest of the
		// message independently so partial headers never lose stream alignment.
		if s.ready.Load() {
			c.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		}
		var first [1]byte
		if _, err := io.ReadFull(c, first[:]); err != nil {
			if n, ok := err.(net.Error); ok && n.Timeout() && s.ready.Load() {
				continue
			}
			return
		}
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		msg, err := readFloorPacket(io.MultiReader(bytes.NewReader(first[:]), c))
		if err != nil {
			return
		}
		tx := binary.BigEndian.Uint16(msg[8:])
		if tx == 0 || binary.BigEndian.Uint32(msg[4:]) != s.conference || binary.BigEndian.Uint16(msg[10:]) != s.user {
			return
		}
		if msg[0]>>5 != 1 {
			send(s.packet(floorError, tx, floorAttr(6, 12)))
			return
		}
		if !s.ready.Load() && msg[1] != hello {
			return
		}
		hasFloor := false
		var code byte
		var details []byte
		for body := msg[12:]; len(body) > 0; {
			if len(body) < 2 {
				return
			}
			l := int(body[1])
			if l < 2 || l > len(body) {
				return
			}
			typ := body[0] >> 1
			if typ == 2 {
				if l != 4 {
					return
				}
				if binary.BigEndian.Uint16(body[2:]) != 1 {
					code = 6
				}
				hasFloor = true
			} else if body[0]&1 != 0 && (typ == 0 || typ > 18) {
				code = 4
				if len(details) < 126 {
					details = append(details, typ<<1)
				}
			}
			body = body[(l+3)&^3:]
		}
		if code != 0 {
			if !send(s.packet(floorError, tx, floorAttr(6, append([]byte{code}, details...)...))) {
				return
			}
			continue
		}
		var reply []byte
		switch msg[1] {
		case hello:
			primitives := floorAttr(11, floorRequest, floorRequestStatus, floorQuery, floorStatus, hello, helloAck, floorError, goodbye, goodbyeAck)
			types := floorAttr(10, 2<<1, 5<<1, 6<<1, 10<<1, 11<<1, 15<<1, 17<<1, 18<<1)
			if !send(s.packet(helloAck, tx, primitives, types)) {
				return
			}
			s.ready.Store(true)
			continue
		case floorQuery:
			subscribed = hasFloor
			if subscribed {
				select {
				case <-s.changed:
				default:
				}
				reply = s.status(tx)
			} else {
				reply = s.packet(floorStatus, tx)
			}
		case floorRequest:
			// A client cannot acquire the room's presentation floor from this leg.
			reply = s.packet(floorRequestStatus, tx, floorInformation(2, 4))
		case goodbye:
			send(s.packet(goodbyeAck, tx))
			return
		default:
			reply = s.packet(floorError, tx, floorAttr(6, 3))
		}
		if !send(reply) {
			return
		}
	}
}
