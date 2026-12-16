// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/meetingmedia"
)

type Server struct {
	ffmpeg       string
	transcodes   chan struct{}
	spare        map[string][]Route
	setups       chan struct{}
	listen, peer netip.AddrPort
	origin       string
	http         *http.Client
	routes       map[string]Route
	mu           sync.Mutex
	busy         map[string]bool
	sessions     map[string]*dialog
	active       sync.WaitGroup
}

type dialog struct {
	ack  chan struct{}
	stop context.CancelFunc
	seq  uint32
}

func New(cfg Config) (*Server, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	client, err := meetingmedia.HTTPClient(cfg.CAFile)
	if err != nil {
		return nil, err
	}
	client.Timeout = 12 * time.Second
	// Keep established HTTPS connections warm and queue bursts locally rather
	// than opening one TLS connection per simultaneous heartbeat.
	if transport, ok := client.Transport.(*http.Transport); ok {
		transport.MaxConnsPerHost = 16
		transport.MaxIdleConnsPerHost = 16
	}
	s := &Server{listen: netip.MustParseAddrPort(cfg.Listen), peer: netip.MustParseAddrPort(cfg.TrustedPeer), origin: cfg.Origin, http: client, routes: map[string]Route{}, busy: map[string]bool{}, sessions: map[string]*dialog{}}
	s.spare = make(map[string][]Route, len(cfg.Routes))
	// Cap parallel ICE/DTLS handshakes and TLS admission requests, without
	// serializing established calls or touching another route's credentials.
	s.setups = make(chan struct{}, 24)
	if cfg.FFmpeg != "" {
		limit := cfg.MaxTranscodes
		if limit == 0 {
			limit = 2
		}
		s.ffmpeg = cfg.FFmpeg
		s.transcodes = make(chan struct{}, limit)
	}
	for _, r := range cfg.Routes {
		s.routes[r.Number] = r
		s.spare[r.Number] = r.expand()
	}
	return s, nil
}

// Reject unknown sources before the transaction layer. Responses are pinned
// to the same endpoint even when the Contact or Via says otherwise.
type privateTrunk struct {
	net.PacketConn
	peer netip.AddrPort
}

func (l privateTrunk) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, addr, err := l.PacketConn.ReadFrom(p)
		if err != nil {
			return n, addr, err
		}
		if addr.String() == l.peer.String() && n < 16384 {
			return n, addr, nil
		}
	}
}
func (l privateTrunk) WriteTo(p []byte, addr net.Addr) (int, error) {
	if addr.String() != l.peer.String() {
		return 0, errors.New("unexpected SIP destination")
	}
	return l.PacketConn.WriteTo(p, addr)
}

func (s *Server) Serve(parent context.Context) error {
	l, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(s.listen))
	if err != nil {
		return err
	}
	return s.serve(parent, l)
}

func (s *Server) serve(parent context.Context, l net.PacketConn) error {
	defer l.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	// The UDP parser otherwise logs complete malformed SIP datagrams.
	ua, err := sipgo.NewUA(sipgo.WithUserAgent("Tayga Gateway"), sipgo.WithUserAgentHostname(s.listen.Addr().String()),
		sipgo.WithUserAgentTransportLayerOptions(sip.WithTransportLayerLogger(slog.New(slog.DiscardHandler))))
	if err != nil {
		return err
	}
	defer ua.Close()
	srv, err := sipgo.NewServer(ua)
	if err != nil {
		return err
	}
	client, err := sipgo.NewClient(ua, sipgo.WithClientConnectionAddr(s.listen.String()), sipgo.WithClientHostname(s.listen.Addr().String()), sipgo.WithClientPort(int(s.listen.Port())))
	if err != nil {
		return err
	}
	srv.OnInvite(func(req *sip.Request, tx sip.ServerTransaction) { s.invite(ctx, client, req, tx) })
	srv.OnAck(s.onAck)
	srv.OnBye(s.onBye)
	srv.OnOptions(func(req *sip.Request, tx sip.ServerTransaction) {
		res := sip.NewResponseFromRequest(req, 200, "OK", nil)
		res.AppendHeader(sip.NewHeader("Allow", "INVITE, ACK, CANCEL, BYE, OPTIONS"))
		_ = tx.Respond(res)
	})
	end := context.AfterFunc(ctx, func() { l.Close() })
	defer end()
	err = srv.ServeUDP(privateTrunk{l, s.peer})
	s.mu.Lock()
	cancel()
	s.mu.Unlock()
	s.active.Wait()
	s.http.CloseIdleConnections()
	return err
}

func (s *Server) onAck(req *sip.Request, _ sip.ServerTransaction) {
	id, err := sip.DialogIDFromRequestUAS(req)
	if err != nil || req.CSeq() == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.sessions[id]; d != nil && d.seq == req.CSeq().SeqNo {
		select {
		case d.ack <- struct{}{}:
		default:
		}
	}
}
func (s *Server) onBye(req *sip.Request, tx sip.ServerTransaction) {
	id, err := sip.DialogIDFromRequestUAS(req)
	s.mu.Lock()
	d := s.sessions[id]
	s.mu.Unlock()
	if err != nil || d == nil || req.CSeq() == nil || req.CSeq().SeqNo <= d.seq {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 481, "No such dialog", nil))
		return
	}
	d.stop()
	_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
}

func (s *Server) invite(parent context.Context, client *sipgo.Client, req *sip.Request, tx sip.ServerTransaction) {
	reject := func(code int, msg string) { _ = tx.Respond(sip.NewResponseFromRequest(req, code, msg, nil)) }
	route, ok := s.routes[req.Recipient.User]
	if !ok {
		reject(404, "Unknown extension")
		return
	}
	if req.From() == nil || !req.From().Params.Has("tag") || req.To() == nil || req.CSeq() == nil || req.CallID() == nil || req.Contact() == nil {
		reject(400, "Bad request")
		return
	}
	if req.To().Params.Has("tag") {
		reject(488, "Re-INVITE not supported")
		return
	}
	if c := req.GetHeader("Content-Type"); c == nil || !strings.EqualFold(strings.TrimSpace(strings.SplitN(c.Value(), ";", 2)[0]), "application/sdp") {
		reject(415, "SDP required")
		return
	}
	s.mu.Lock()
	if parent.Err() != nil {
		s.mu.Unlock()
		return
	}
	if s.busy[route.Number] {
		s.mu.Unlock()
		reject(486, "Busy Here")
		return
	}
	pool := s.spare[route.Number]
	route = pool[len(pool)-1]
	s.spare[route.Number] = pool[:len(pool)-1]
	s.busy[route.Number] = len(pool) == 1
	s.active.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.spare[route.Number] = append(s.spare[route.Number], route)
		delete(s.busy, route.Number)
		s.mu.Unlock()
		s.active.Done()
	}()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if !tx.OnCancel(func(*sip.Request) { cancel() }) {
		return
	}
	media, err := s.negotiateSDP(req.Body(), route.Video)
	if err != nil {
		reject(488, "Not Acceptable Here")
		return
	}
	defer media.close()
	if tx.Respond(sip.NewResponseFromRequest(req, 100, "Trying", nil)) != nil {
		return
	}
	setup, stopSetup := context.WithTimeout(ctx, 24*time.Second)
	defer stopSetup()
	select {
	case s.setups <- struct{}{}:
	case <-setup.Done():
		if ctx.Err() == nil {
			reject(503, "Gateway busy")
		}
		return
	}
	m, err := s.join(setup, route, media)
	<-s.setups
	stopSetup()
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("extension %s: %v", route.Number, err)
			reject(480, "Meeting unavailable")
		}
		return
	}
	defer m.leave()
	if ctx.Err() != nil {
		return
	}
	res := sip.NewSDPResponseFromRequest(req, media.answer)
	res.AppendHeader(&sip.ContactHeader{Address: sip.Uri{Scheme: "sip", User: route.Number, Host: s.listen.Addr().String(), Port: int(s.listen.Port())}})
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
	log.Printf("extension %s connected, G.711 PT %d, video=%t", route.Number, media.audio.payload, media.video != nil)
	if err = m.bridge(ctx); err != nil && ctx.Err() == nil {
		log.Printf("extension %s ended: %v", route.Number, err)
		s.hangup(ctx, client, req, res)
	}
}

// 2xx retransmission belongs to the SIP endpoint. Do not start forwarding
// any media until a matching ACK has confirmed the call.
func (s *Server) confirm(ctx context.Context, tx sip.ServerTransaction, res *sip.Response, d *dialog) bool {
	timeout := time.NewTimer(32 * time.Second)
	defer timeout.Stop()
	for delay := 500 * time.Millisecond; ; delay = min(delay*2, 4*time.Second) {
		if tx.Respond(res) != nil {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-timeout.C:
			return false
		case <-tx.Done():
			return false
		case <-d.ack:
			return true
		case ack := <-tx.Acks():
			if ack != nil {
				s.onAck(ack, nil)
			}
		case <-time.After(delay):
		}
	}
}

// The private trunk is the sole signaling next hop. The remote Contact
// supplies the dialog's request URI, never a network destination.
func (s *Server) hangup(parent context.Context, client *sipgo.Client, req *sip.Request, res *sip.Response) {
	bye := sip.NewRequest(sip.BYE, req.Contact().Address)
	bye.AppendHeader(sip.NewHeader("Via", fmt.Sprintf("SIP/2.0/UDP %s;branch=%s;rport", s.listen, sip.GenerateBranch())))
	bye.AppendHeader(sip.NewHeader("Max-Forwards", "70"))
	from, to := res.To().AsFrom(), req.From().AsTo()
	bye.AppendHeader(&from)
	bye.AppendHeader(&to)
	bye.AppendHeader(sip.HeaderClone(req.CallID()))
	bye.AppendHeader(&sip.CSeqHeader{SeqNo: 1, MethodName: sip.BYE})
	bye.SetBody(nil)
	bye.SetTransport("UDP")
	bye.SetDestination(s.peer.String())
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	if _, err := client.Do(ctx, bye); err != nil && parent.Err() == nil {
		log.Print("trunk did not acknowledge BYE")
	}
}
