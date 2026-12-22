package sipserver

import (
	"bytes"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/dtls/v3"
)

func securePhone(t string) bool { return t == "TLS" || t == "DTLS" }
func legTransport(t string) string {
	if t == "" {
		return "UDP"
	}
	return t
}

// sipgo implements datagram transactions on its UDP transport. DTLS uses a
// separate UA, whose only datagram socket wraps established DTLS associations.
func dialogTransport(t string) string {
	if t == "DTLS" {
		return "UDP"
	}
	return legTransport(t)
}
func dialogInvite(r *sip.Request) *sip.Request {
	if r.Transport() == "DTLS" {
		r.SetTransport("UDP")
	}
	return r
}

func (s *Server) startTCP(srv *sipgo.Server, addr string) error {
	raw, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	client, err := sipgo.NewClient(s.ua, sipgo.WithClientAddr(raw.Addr().String()), sipgo.WithClientNAT(), sipgo.WithClientLogger(s.log))
	if err != nil {
		raw.Close()
		return err
	}
	uri, _ := flowURI("tayga", raw.Addr().String(), "TCP")
	s.tcpPort = uri.Port
	s.tcpDialogs = sipgo.DialogUA{Client: client, RewriteContact: true, ContactHDR: sip.ContactHeader{Address: uri}}
	s.tcpListener = raw
	s.tcpDone = make(chan struct{})
	go func() {
		defer close(s.tcpDone)
		err := srv.ServeTCP(&admittedListener{Listener: raw, gate: s.admission, slots: make(chan struct{}, 2048)})
		if err != nil && !errors.Is(err, net.ErrClosed) {
			s.log.Error("SIP TCP listener stopped", "error", err)
		}
	}()
	return nil
}

func (s *Server) closeTransports() {
	if s.tcpListener != nil {
		s.tcpListener.Close()
		<-s.tcpDone
	}
	if s.tlsConn != nil {
		s.tlsConn.Close()
		<-s.tlsDone
	}
	if s.dtls != nil {
		s.dtls.Close()
		<-s.dtlsDone
		s.dtlsUA.Close()
	}
}

type dtlsPacket struct {
	from net.Addr
	b    []byte
}
type dtlsSocket struct {
	listener net.Listener
	packets  chan dtlsPacket
	done     chan struct{}
	peers    sync.Map
	once     sync.Once
	wg       sync.WaitGroup
}

func (s *Server) startDTLS(addr string, conf *tls.Config) error {
	local, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		return err
	}
	l, err := dtls.ListenWithOptions("udp4", local, dtls.WithGetCertificate(func(*dtls.ClientHelloInfo) (*tls.Certificate, error) { return conf.GetCertificate(nil) }))
	if err != nil {
		return err
	}
	ua, err := sipgo.NewUA(sipgo.WithUserAgent("Tayga"), sipgo.WithUserAgentHostname(s.addr.Addr().String()),
		sipgo.WithUserAgentTransactionLayerOptions(sip.WithTransactionLayerLogger(s.log)),
		sipgo.WithUserAgentTransportLayerOptions(sip.WithTransportLayerLogger(s.log)))
	if err != nil {
		l.Close()
		return err
	}
	raw := l.Addr().String()
	client, err := sipgo.NewClient(ua, sipgo.WithClientAddr(raw), sipgo.WithClientConnectionAddr(raw), sipgo.WithClientNAT(), sipgo.WithClientLogger(s.log))
	if err != nil {
		l.Close()
		ua.Close()
		return err
	}
	srv, err := sipgo.NewServer(ua, sipgo.WithServerLogger(s.log))
	if err != nil {
		l.Close()
		ua.Close()
		return err
	}
	uri, _ := flowURI("tayga", raw, "DTLS")
	s.dtlsPort = uri.Port
	s.dtlsDialogs = sipgo.DialogUA{Client: client, RewriteContact: true, ContactHDR: sip.ContactHeader{Address: uri}}
	socket := &dtlsSocket{listener: &admittedListener{Listener: l, gate: s.admission, slots: make(chan struct{}, 512)}, packets: make(chan dtlsPacket, 128), done: make(chan struct{})}
	s.dtls, s.dtlsUA, s.dtlsDone = socket, ua, make(chan struct{})
	s.bindMethods(srv, true)
	ready := make(chan struct{})
	go func() {
		defer close(s.dtlsDone)
		if err := srv.ServeUDP(&sipListener{PacketConn: socket, ready: ready}); err != nil && !errors.Is(err, net.ErrClosed) {
			s.log.Error("SIP DTLS listener stopped", "error", err)
		}
	}()
	select {
	case <-ready:
	case <-s.dtlsDone:
		return errors.New("SIP DTLS listener stopped during startup")
	}
	socket.wg.Go(socket.accept)
	return nil
}
func (d *dtlsSocket) accept() {
	for {
		conn, err := d.listener.Accept()
		if err != nil {
			return
		}
		addr := conn.RemoteAddr().String()
		d.peers.Store(addr, conn)
		select {
		case <-d.done:
			d.peers.CompareAndDelete(addr, conn)
			conn.Close()
			return
		default:
		}
		select {
		case <-d.done:
			conn.Close()
			d.peers.Delete(addr)
			return
		default:
		}
		d.wg.Go(func() {
			defer conn.Close()
			defer d.peers.CompareAndDelete(addr, conn)
			_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
			buf := make([]byte, 16384)
			for {
				n, err := conn.Read(buf)
				if err != nil {
					return
				}
				_ = conn.SetDeadline(time.Now().Add(15 * time.Minute))
				select {
				case d.packets <- dtlsPacket{conn.RemoteAddr(), bytes.Clone(buf[:n])}:
				case <-d.done:
					return
				}
			}
		})
	}
}
func (d *dtlsSocket) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		select {
		case msg := <-d.packets:
			if len(msg.b) <= len(p) {
				return copy(p, msg.b), msg.from, nil
			}
		case <-d.done:
			return 0, nil, net.ErrClosed
		}
	}
}
func (d *dtlsSocket) WriteTo(p []byte, remote net.Addr) (int, error) {
	v, ok := d.peers.Load(remote.String())
	if !ok {
		return 0, net.ErrClosed
	}
	// Never rewrite the body, downstream Via headers or a remote response Via.
	data := p
	if !bytes.HasPrefix(p, []byte("SIP/2.0 ")) {
		if i := bytes.Index(p, []byte("\r\n\r\n")); i > 0 {
			const via = "\r\nVia: SIP/2.0/UDP "
			if bytes.Contains(p[:i], []byte(via)) {
				data = bytes.Replace(p, []byte(via), []byte("\r\nVia: SIP/2.0/DTLS "), 1)
			}
		}
	}
	conn := v.(net.Conn)
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(data); err != nil {
		return 0, err
	}
	return len(p), nil
}
func (d *dtlsSocket) Close() error {
	d.once.Do(func() {
		close(d.done)
		d.listener.Close()
		d.peers.Range(func(_, v any) bool { v.(net.Conn).Close(); return true })
		d.wg.Wait()
	})
	return nil
}
func (d *dtlsSocket) LocalAddr() net.Addr              { return d.listener.Addr() }
func (d *dtlsSocket) SetDeadline(time.Time) error      { return errors.ErrUnsupported }
func (d *dtlsSocket) SetReadDeadline(time.Time) error  { return errors.ErrUnsupported }
func (d *dtlsSocket) SetWriteDeadline(time.Time) error { return errors.ErrUnsupported }

// ReadInvite receives a freshly built contact from flowURI, with all
// client-supplied URI parameters removed.
func (s *Server) inboundTransport(in *sipgo.DialogServerSession) string {
	req := in.InviteRequest
	if c := req.Contact(); c != nil && c.Address.UriParams != nil {
		if v, _ := c.Address.UriParams.Get("transport"); v == "dtls" {
			return "DTLS"
		}
	}
	return req.Transport()
}
