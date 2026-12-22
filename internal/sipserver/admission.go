package sipserver

import (
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/config"
	"golang.org/x/time/rate"
)

type admissionSource struct {
	bucket  *rate.Limiter
	touched time.Time
}

type admission struct {
	mu       sync.Mutex
	networks []netip.Prefix
	sources  map[netip.Addr]admissionSource
	total    *rate.Limiter
	perIP    int
}

func newAdmission(cfg config.SIPSecurityConfig) (*admission, error) {
	networks, err := cfg.Networks()
	if err != nil {
		return nil, err
	}
	perIP, total := cfg.RequestsPerIP, cfg.RequestsTotal
	if perIP == 0 {
		perIP = 50
	}
	if total == 0 {
		total = 1000
	}
	return &admission{
		networks: networks, sources: make(map[netip.Addr]admissionSource), perIP: perIP,
		total: rate.NewLimiter(rate.Limit(total), total*2),
	}, nil
}

func (a *admission) allow(now time.Time, ip netip.Addr, trusted bool) bool {
	if !trusted && len(a.networks) > 0 && !slices.ContainsFunc(a.networks, func(in netip.Prefix) bool {
		return in.Contains(ip)
	}) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	source, found := a.sources[ip]
	if !found {
		if len(a.sources) >= 16384 || !a.total.AllowN(now, 1) {
			return false
		}
		a.sources[ip] = admissionSource{rate.NewLimiter(rate.Limit(a.perIP), a.perIP*2), now}
		a.sources[ip].bucket.AllowN(now, 1)
		return true
	}
	if !source.bucket.AllowN(now, 1) || !a.total.AllowN(now, 1) {
		return false
	}
	source.touched = now
	a.sources[ip] = source
	return true
}

func (a *admission) expire(now time.Time) {
	a.mu.Lock()
	for ip, source := range a.sources {
		if now.Sub(source.touched) >= 2*time.Minute {
			delete(a.sources, ip)
		}
	}
	a.mu.Unlock()
}

func (s *Server) admit(fn func(*sip.Request, sip.ServerTransaction)) func(*sip.Request, sip.ServerTransaction) {
	return func(req *sip.Request, tx sip.ServerTransaction) {
		source, err := netip.ParseAddrPort(req.Source())
		if err != nil {
			return
		}
		trusted := req.Transport() == "UDP" && s.internalBrowser(req.Source())
		if !trusted && req.Transport() == "UDP" && (req.Method == sip.INVITE || req.Method == sip.OPTIONS) {
			trusted = slices.ContainsFunc(s.routing.active.Load().trunks, func(t *trunk) bool { return t.accepts(req.Source()) })
		}
		if !s.admission.allow(time.Now(), source.Addr().Unmap(), trusted) {
			// Suppress replies on UDP to limit reflection from spoofed sources.
			if securePhone(req.Transport()) {
				respond(req, tx, 503, "Service Unavailable", sip.NewHeader("Retry-After", "1"))
			}
			return
		}
		fn(req, tx)
	}
}

func (s *Server) internalBrowser(source string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.webSources[source] != nil
}

type admittedListener struct {
	net.Listener
	gate  *admission
	slots chan struct{}
}

func (l *admittedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		source, err := netip.ParseAddrPort(conn.RemoteAddr().String())
		if err == nil && l.gate.allow(time.Now(), source.Addr().Unmap(), false) {
			select {
			case l.slots <- struct{}{}:
				return &admittedConnection{Conn: conn, release: func() { <-l.slots }}, nil
			default:
			}
		}
		_ = conn.Close()
	}
}

type admittedConnection struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *admittedConnection) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
