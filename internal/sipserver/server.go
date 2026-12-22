// Package sipserver provides Tayga's embedded LAN telephony service.
package sipserver

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

const (
	realm         = "Tayga SIP"
	defaultExpiry = 300
	maximumExpiry = 3600
	nonceLifetime = 2 * time.Minute
	maxCallTime   = 12 * time.Hour
)

type registration struct {
	sessionID string
	contact   sip.Uri
	source    string
	transport string
	callID    string
	cseq      uint32
	expires   time.Time
	refreshed time.Time
}

type sipListener struct {
	net.PacketConn
	ready chan struct{}
	once  sync.Once
}

func (l *sipListener) ReadFrom(buf []byte) (int, net.Addr, error) {
	// sipgo adds the listener to its outgoing UDP connection pool before reading.
	l.once.Do(func() { close(l.ready) })
	return l.PacketConn.ReadFrom(buf)
}

type Server struct {
	directory               *auth.Layer
	log                     *slog.Logger
	store                   storage.Driver
	ctx                     context.Context
	cancel                  context.CancelFunc
	conn                    net.PacketConn
	ua                      *sipgo.UserAgent
	dialogs                 sipgo.DialogUA
	secureDialogs           sipgo.DialogUA
	tcpDialogs, dtlsDialogs sipgo.DialogUA
	tcpListener             net.Listener
	tcpDone                 chan struct{}
	tcpPort, dtlsPort       int
	dtlsUA                  *sipgo.UserAgent
	dtls                    *dtlsSocket
	dtlsDone                chan struct{}

	tlsConn      net.Listener
	tlsExpiry    func() *time.Time
	tlsDone      chan struct{}
	tlsPort      int
	tlsHost      string
	requireTLS   bool
	admission    *admission
	provisioning *phoneProvisioning
	routing      routingManager
	sipDNS       sipResolver
	office       map[officeKey]*officeLine
	diagnostics  diagnostics
	voicePorts   mediaPortPool
	webRTC       *webRTC
	webPhones    map[string]*webPhone
	webSources   map[string]*webPhone
	addr         netip.AddrPort
	host         string
	key          [32]byte

	queueMu      sync.Mutex
	queueOffers  map[queueOfferKey]*queueOffer
	queueWaiting map[queueKey][]string
	callbacks    map[string]*queueCallback
	talking      map[string]int
	lastCallEnd  map[queueKey]time.Time

	mu             sync.Mutex
	registrations  map[string]registration
	nonces         map[string]time.Time
	legs           map[string]callLeg
	ringingPickups map[string][]*ringingPickup
	busy           map[string]int
	transfers      map[string]transferTicket
	closing        bool
	ready          chan struct{}
	handlers       sync.WaitGroup
	done           chan struct{}
	closeOnce      sync.Once
}

// Start binds the UDP socket before returning so an unusable configuration fails startup.
func Start(ctx context.Context, cfg config.SIPConfig, hostname string, store storage.Driver, log *slog.Logger, secretsKey ...[]byte) (*Server, error) {
	return StartWithCertificates(ctx, cfg, hostname, store, log, nil, secretsKey...)
}

// StartWithCertificates lets the SIP TLS listener use certificates issued from the admin panel.
func StartWithCertificates(ctx context.Context, cfg config.SIPConfig, hostname string, store storage.Driver, log *slog.Logger, certificates SIPCertificates, secretsKey ...[]byte) (*Server, error) {
	return StartWithDirectory(ctx, cfg, hostname, store, log, certificates, nil, secretsKey...)
}

// StartWithDirectory also enforces LDAP eligibility for extensions with
// independent SIP credentials. The directory is shared with the web server.
func StartWithDirectory(ctx context.Context, cfg config.SIPConfig, hostname string, store storage.Driver, log *slog.Logger, certificates SIPCertificates, directory *auth.Layer, secretsKey ...[]byte) (*Server, error) {
	admission, err := newAdmission(cfg.Security)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenPacket("udp", cfg.Listen)
	if err != nil {
		return nil, err
	}
	addr, err := netip.ParseAddrPort(conn.LocalAddr().String())
	if err != nil {
		conn.Close()
		return nil, err
	}
	ua, err := sipgo.NewUA(sipgo.WithUserAgent("Tayga"), sipgo.WithUserAgentHostname(addr.Addr().String()),
		sipgo.WithUserAgentTransactionLayerOptions(sip.WithTransactionLayerLogger(log)),
		sipgo.WithUserAgentTransportLayerOptions(sip.WithTransportLayerLogger(log)))
	if err != nil {
		conn.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &Server{
		ready: make(chan struct{}), admission: admission, directory: directory, sipDNS: net.DefaultResolver,
		log: log, store: store, ctx: ctx, cancel: cancel, conn: conn, addr: addr, host: hostname, ua: ua,
		registrations: make(map[string]registration), nonces: make(map[string]time.Time),
		legs: make(map[string]callLeg), ringingPickups: make(map[string][]*ringingPickup), busy: make(map[string]int), transfers: make(map[string]transferTicket), done: make(chan struct{}),
		webPhones: make(map[string]*webPhone), webSources: make(map[string]*webPhone),
		queueOffers: make(map[queueOfferKey]*queueOffer), queueWaiting: make(map[queueKey][]string),
		callbacks: make(map[string]*queueCallback),
		talking:   make(map[string]int), lastCallEnd: make(map[queueKey]time.Time),
	}
	rand.Read(s.key[:])
	s.routing.bootstrap = cfg
	if addr.Addr().Is4() {
		s.voicePorts = mediaPortPool{bind: addr.Addr(), min: 30000, max: 39999}
	}
	if len(secretsKey) > 0 {
		s.routing.key = secretsKey[0]
	}
	client, err := sipgo.NewClient(ua, sipgo.WithClientAddr(addr.String()), sipgo.WithClientConnectionAddr(addr.String()),
		sipgo.WithClientNAT(), sipgo.WithClientLogger(log))
	if err != nil {
		cancel()
		ua.Close()
		conn.Close()
		return nil, err
	}
	s.dialogs = sipgo.DialogUA{Client: client, RewriteContact: true,
		ContactHDR: sip.ContactHeader{Address: sip.Uri{User: "tayga", Host: addr.Addr().String(), Port: int(addr.Port())}}}
	rows, err := s.store.ListSIPRouting(ctx)
	if err != nil {
		cancel()
		ua.Close()
		conn.Close()
		return nil, err
	}
	snapshot, err := s.compileRouting(rows)
	if err != nil {
		cancel()
		ua.Close()
		conn.Close()
		return nil, err
	}
	s.routing.active.Store(snapshot)
	if err := s.restoreQueueCallbacks(ctx); err != nil {
		cancel()
		ua.Close()
		conn.Close()
		return nil, fmt.Errorf("restore SIP queue callbacks: %w", err)
	}
	if err := s.prepareOffice(cfg); err != nil {
		cancel()
		ua.Close()
		conn.Close()
		return nil, err
	}
	if cfg.WebRTC != nil {
		s.webRTC, err = openWebRTC(*cfg.WebRTC)
		if err != nil {
			cancel()
			ua.Close()
			conn.Close()
			return nil, err
		}
	}
	server, err := sipgo.NewServer(ua, sipgo.WithServerLogger(log))
	if err != nil {
		if s.webRTC != nil {
			s.webRTC.close()
		}
		cancel()
		ua.Close()
		conn.Close()
		return nil, err
	}
	s.bindMethods(server, false)
	if cfg.TCPListen != "" {
		if err := s.startTCP(server, cfg.TCPListen); err != nil {
			cancel()
			ua.Close()
			conn.Close()
			if s.webRTC != nil {
				s.webRTC.close()
			}
			return nil, err
		}
	}
	if cfg.TLS != nil {
		if err := s.startTLS(server, *cfg.TLS, certificates, cfg.DTLSListen); err != nil {
			cancel()
			s.closeTransports()
			ua.Close()
			conn.Close()
			if s.webRTC != nil {
				s.webRTC.close()
			}
			return nil, err
		}
	}

	listener := &sipListener{PacketConn: conn, ready: make(chan struct{})}
	go func() {
		defer close(s.done)
		if err := server.ServeUDP(listener); err != nil && !errors.Is(err, net.ErrClosed) {
			log.Error("SIP listener stopped", "error", err)
		}
	}()
	select {
	case <-listener.ready:
	case <-s.done:
		s.Close()
		return nil, errors.New("SIP listener stopped during startup")
	}
	if cfg.Provisioning != nil {
		p, err := s.startProvisioning(*cfg.Provisioning)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.provisioning = p
	}
	close(s.ready)
	go s.expire()
	s.publishRouting(snapshot)
	if len(s.office) > 0 {
		s.handlers.Go(s.watchOffice)
	}
	s.handlers.Go(s.watchRouting)
	s.handlers.Go(s.watchQueueCallbacks)
	log.Info("SIP listener enabled", "udp", addr)
	return s, nil
}

func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		s.cancel()
		if s.provisioning != nil {
			s.provisioning.close()
		}
		s.closeTransports()
		s.conn.Close()
		<-s.done
		s.ua.Close()
		s.handlers.Wait()
		if s.webRTC != nil {
			s.webRTC.close()
		}
	})
}

func (s *Server) handle(fn func(*sip.Request, sip.ServerTransaction)) func(*sip.Request, sip.ServerTransaction) {
	return func(req *sip.Request, tx sip.ServerTransaction) {
		// Don't admit early TCP calls until the TLS policy and all transports are ready.
		select {
		case <-s.ready:
		case <-s.ctx.Done():
			return
		}
		s.mu.Lock()
		if s.closing {
			s.mu.Unlock()
			return
		}
		s.handlers.Add(1)
		s.mu.Unlock()
		defer s.handlers.Done()
		if req.CallID() == nil || req.CSeq() == nil || req.To() == nil || req.From() == nil || req.CSeq().MethodName != req.Method {
			if req.Method != sip.ACK {
				respond(req, tx, 400, "Bad Request")
			}
			return
		}
		fn(req, tx)
	}
}

func (s *Server) expire() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	var lastPrune time.Time
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-ticker.C:
			s.admission.expire(now)
			s.mu.Lock()
			for id, reg := range s.registrations {
				if !now.Before(reg.expires) {
					s.forgetRegistration(reg)
					delete(s.registrations, id)
				}
			}
			for nonce, until := range s.nonces {
				if !now.Before(until) {
					delete(s.nonces, nonce)
				}
			}
			for user, ticket := range s.transfers {
				if !now.Before(ticket.expiry) {
					delete(s.transfers, user)
				}
			}
			s.mu.Unlock()
			if now.Sub(lastPrune) >= time.Hour {
				ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
				if err := s.store.PruneSIPCallLog(ctx, now.AddDate(0, 0, -30).UnixMilli()); err == nil {
					lastPrune = now
				} else if s.ctx.Err() == nil {
					s.log.Warn("cannot prune the SIP call log", "error", err)
				}
				cancel()
			}
		}
	}
}

func (s *Server) localURI(uri sip.Uri, user *storage.User) bool {
	_, domain, _ := strings.Cut(user.Email, "@")
	ipHost := strings.TrimSuffix(strings.TrimPrefix(uri.Host, "["), "]")
	return (strings.EqualFold(ipHost, s.addr.Addr().String()) || strings.EqualFold(uri.Host, s.host) ||
		strings.EqualFold(uri.Host, domain) || s.tlsHost != "" && strings.EqualFold(uri.Host, s.tlsHost)) &&
		(uri.Port == 0 || uri.Port == int(s.addr.Port()) || uri.Port == s.tlsPort || uri.Port == s.tcpPort || uri.Port == s.dtlsPort)
}

func respond(req *sip.Request, tx sip.ServerTransaction, code int, reason string, headers ...sip.Header) {
	res := sip.NewResponseFromRequest(req, code, reason, nil)
	for _, h := range headers {
		res.AppendHeader(h)
	}
	_ = tx.Respond(res)
}

func sourceURI(user, source string) (sip.Uri, error) {
	addr, err := netip.ParseAddrPort(source)
	if err != nil {
		return sip.Uri{}, fmt.Errorf("invalid source: %w", err)
	}
	return sip.Uri{User: user, Host: addr.Addr().String(), Port: int(addr.Port())}, nil
}

func (s *Server) bindMethods(server *sipgo.Server, dtls bool) {
	handle := s.handle
	if dtls {
		handle = func(f func(*sip.Request, sip.ServerTransaction)) func(*sip.Request, sip.ServerTransaction) {
			return s.handle(func(req *sip.Request, tx sip.ServerTransaction) {
				// Transport identity comes from the authenticated listener, never from Via.
				packet := req.Clone()
				packet.SetTransport("DTLS")
				f(packet, tx)
			})
		}
	}
	server.OnRegister(handle(s.admit(s.register)))
	if len(s.office) > 0 {
		server.OnNotify(handle(s.admit(s.officeNotify)))
	}
	server.OnInvite(handle(s.admit(s.invite)))
	server.OnAck(handle(s.ack))
	server.OnBye(handle(s.bye))
	server.OnRefer(handle(s.refer))
	server.OnInfo(handle(s.receiveDigit))
	server.OnOptions(handle(s.admit(func(req *sip.Request, tx sip.ServerTransaction) {
		respond(req, tx, 200, "OK", sip.NewHeader("Allow", "REGISTER, INVITE, ACK, CANCEL, BYE, REFER, OPTIONS"))
	})))
}
