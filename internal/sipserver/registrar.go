package sipserver

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

// Each user has a separate upstream dialog. Local Digest is always verified
// by Tayga. Neither the client's Authorization nor the PBX password is proxied.
type officeKey struct{ tenant, extension string }
type officeLine struct {
	key         officeKey
	profile     *config.SIPRegistrar
	line        config.SIPRegistrarLine
	base        *trunk
	networks    []netip.Prefix
	mu          sync.Mutex
	callID, tag string
	seq         uint32
	current     atomic.Pointer[officeBinding]
}
type officeBinding struct {
	route            *trunk
	credential       string
	expires, refresh time.Time
}

func (s *Server) prepareOffice(cfg config.SIPConfig) error {
	if err := cfg.ValidateRegistrars(); err != nil {
		return err
	}
	s.office = make(map[officeKey]*officeLine)
	for i := range cfg.Registrars {
		profile := &cfg.Registrars[i]
		tenant, err := s.store.GetTenantByName(s.ctx, profile.Tenant)
		if err != nil {
			return errors.New("SIP registrar tenant unavailable")
		}
		var nets []netip.Prefix
		for _, v := range profile.SourceNetworks {
			nets = append(nets, netip.MustParsePrefix(v))
		}
		for _, u := range profile.Lines {
			spec := config.SIPTrunkConfig{Name: "registrar-" + u.Extension, Peer: profile.Peers[0], Domain: profile.Domain, Username: u.Username, PasswordEnv: u.PasswordEnv, CallerID: u.Username, MediaNetworks: profile.MediaNetworks}
			base, err := s.openTrunk(spec, storage.SIPRoutingRecord{TenantID: tenant.ID, TenantName: profile.Tenant}, "")
			if err != nil {
				return err
			}
			base.ports = &s.voicePorts
			base.transport = strings.ToUpper(profile.Transport)
			k := officeKey{tenant.ID, u.Extension}
			s.office[k] = &officeLine{key: k, profile: profile, line: u, base: base, networks: nets, callID: storage.NewID(), tag: storage.NewID(), seq: 1}
		}
	}
	return nil
}
func (s *Server) officeLine(a *storage.SIPExtension) *officeLine {
	return s.office[officeKey{a.TenantID, a.Number}]
}
func (l *officeLine) allowsSource(source string) bool {
	a, e := netip.ParseAddrPort(source)
	return e == nil && slices.ContainsFunc(l.networks, func(n netip.Prefix) bool { return n.Contains(a.Addr().Unmap()) })
}

// Both IP and port must belong to this registrar, including DNS-selected targets.
func (l *officeLine) candidates(ctx context.Context, s *Server) []netip.AddrPort {
	var out []netip.AddrPort
	add := func(peer netip.AddrPort) {
		if peer != s.addr && !slices.Contains(out, peer) {
			out = append(out, peer)
		}
	}
	if l.profile.SRVDomain != "" {
		query, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		_, rr, err := s.sipDNS.LookupSRV(query, "sip", l.profile.Transport, l.profile.SRVDomain+".")
		if err == nil {
			slices.SortStableFunc(rr, func(a, b *net.SRV) int { return int(a.Priority) - int(b.Priority) })
			for _, record := range rr[:min(len(rr), 16)] {
				if record.Target == "" || record.Target == "." || record.Port == 0 {
					continue
				}
				ips, _ := s.sipDNS.LookupNetIP(query, "ip4", strings.TrimSuffix(record.Target, ".")+".")
				for _, ip := range ips {
					a := netip.AddrPortFrom(ip.Unmap(), record.Port)
					if slices.Contains(l.profile.Peers, a.String()) {
						add(a)
					}
				}
			}
		}
	}
	for _, raw := range l.profile.Peers {
		add(netip.MustParseAddrPort(raw))
	}
	return out
}
func (l *officeLine) route(s *Server, peer netip.AddrPort) *trunk {
	t := *l.base
	t.peer = peer
	if len(l.profile.MediaNetworks) == 0 {
		t.mediaNets = []netip.Prefix{netip.PrefixFrom(peer.Addr(), 32)}
	}
	if t.transport == "TCP" {
		t.dialogs = s.tcpDialogs
		t.dialogs.ContactHDR.Address.User = l.line.Username
	}
	return &t
}
func (l *officeLine) send(ctx context.Context, t *trunk, ttl int) (*sip.Response, error) {
	attempt, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	seq := l.seq
	l.seq += 2
	return t.sendRegistration(attempt, l.callID, l.tag, seq, ttl)
}

// Serialize changes only for the affected extension. The server mutex is
// never held while talking to DNS or an upstream registrar.
func (l *officeLine) bind(s *Server, credential string, ttl int) error {
	old := l.current.Load()
	if ttl == 0 {
		if old == nil {
			return nil
		}
		l.current.Store(nil)
		res, e := l.send(s.ctx, old.route, 0)
		if e != nil || !res.IsSuccess() {
			return errors.New("deregistration not confirmed")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, 9*time.Second)
	defer cancel()
	for _, peer := range l.candidates(ctx, s) {
		if ctx.Err() != nil {
			break
		}
		t := l.route(s, peer)
		res, err := l.send(ctx, t, ttl)
		if err == nil && res.StatusCode == 423 {
			if minTTL := expiration(res.GetHeader("Min-Expires"), 0); minTTL > ttl && minTTL <= maximumExpiry {
				ttl = minTTL
				res, err = l.send(ctx, t, ttl)
			}
		}
		if err != nil || res.StatusCode == 408 || res.StatusCode >= 500 {
			continue
		}
		if !res.IsSuccess() {
			return errors.New("user registration rejected")
		}
		lease := ttl
		if h := res.GetHeader("Expires"); h != nil {
			lease = expiration(h, 0)
		}
		if c := res.Contact(); c != nil {
			if v, ok := c.Params.Get("expires"); ok {
				lease = expiration(sip.NewHeader("Expires", v), 0)
			}
		}
		if lease == 0 {
			return errors.New("SIP registrar returned an empty lease")
		}
		now := time.Now()
		lifetime := time.Duration(lease) * time.Second
		l.current.Store(&officeBinding{route: t, credential: credential, expires: now.Add(lifetime), refresh: now.Add(lifetime * 3 / 4)})
		return nil
	}
	return errors.New("no SIP registrar available")
}

func (l *officeLine) active() *officeBinding {
	b := l.current.Load()
	if b == nil || !time.Now().Before(b.expires) {
		return nil
	}
	return b
}
func (l *officeLine) renew(s *Server) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.current.Load()
	if b == nil {
		return
	}
	a, err := s.store.FindSIPExtension(s.ctx, l.key.tenant, l.key.extension)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		next := *b
		next.refresh = time.Now().Add(10 * time.Second)
		l.current.Store(&next)
		return
	}
	reg, phone := s.lookupRegistration(b.credential)
	web := a != nil && s.webDestination(a) != nil
	if a == nil || a.CredentialID != b.credential || (!phone && !web) {
		if l.bind(s, "", 0) != nil {
			s.log.Warn("SIP registrar release not confirmed", "line", l.key.extension)
		}
		return
	}
	if time.Now().Before(b.refresh) {
		return
	}
	ttl := defaultExpiry
	if !web {
		// A short-lived local registration must not create a long PBX lease.
		ttl = max(1, int(time.Until(reg.expires).Seconds()+0.999))
	}
	if err = l.bind(s, b.credential, ttl); err != nil && s.ctx.Err() == nil {
		next := *b
		next.refresh = time.Now().Add(10 * time.Second)
		l.current.Store(&next)
		s.log.Warn("SIP registrar refresh failed", "line", l.key.extension)
	}
	if updated := l.current.Load(); !web && updated != nil && updated.refresh.After(reg.expires) {
		next := *updated
		next.refresh = reg.expires
		l.current.Store(&next)
	}
}
func (s *Server) watchOffice() {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	busy := make(map[*officeLine]bool)
	finished := make(chan *officeLine, 8)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-s.ctx.Done():
			return
		case l := <-finished:
			delete(busy, l)
		case now := <-ticker.C:
			for _, l := range s.office {
				if len(busy) >= cap(finished) {
					break
				}
				b := l.current.Load()
				if b == nil || busy[l] || now.Before(b.refresh) {
					continue
				}
				busy[l] = true
				wg.Go(func() { l.renew(s); finished <- l })
			}
		}
	}
}

// Local service codes and queues take precedence. An explicit PBX prefix
// must not silently fall through to a different tenant or carrier on failure.
func (s *Server) dialOffice(req *sip.Request, tx sip.ServerTransaction, a *storage.SIPExtension, number string) bool {
	l := s.officeLine(a)
	if l == nil || (!webDialNumber(number) || strings.HasPrefix(number, "*")) || !slices.ContainsFunc(l.line.Prefixes, func(p string) bool { return strings.HasPrefix(number, p) }) {
		return false
	}
	b := l.active()
	if b == nil || b.credential != a.CredentialID {
		respond(req, tx, 503, "Registration Unavailable")
		return true
	}
	t := b.route
	record := storage.SIPCall{TenantID: a.TenantID, CallerID: a.UserID, CallerExtension: a.Number, CalleeExtension: number, Direction: "outbound", Trunk: t.name}
	traceRoute(tx, "registrar", number, t.name)
	s.placeCall(req, tx, record, t.remoteURI(t.callerID), callPeer{carrier: true, trunk: t, source: t.peer.String(), transport: t.transport})
	return true
}

func (s *Server) officeReturn(req *sip.Request) (*officeLine, *trunk) {
	if len(s.office) == 0 {
		return nil, nil
	}
	for _, l := range s.office {
		if req.Recipient.User != l.line.Username || req.Transport() != l.base.transport {
			continue
		}
		b := l.active()
		if b == nil || (!b.route.accepts(req.Source()) && !slices.Contains(l.profile.ReturnPeers, req.Source())) {
			continue
		}
		a, e := s.store.FindSIPExtension(s.ctx, l.key.tenant, l.key.extension)
		if e != nil || a == nil || a.CredentialID != b.credential {
			continue
		}
		t := l.route(s, netip.MustParseAddrPort(req.Source()))
		return l, t
	}
	return nil, nil
}

// Relay only unsolicited message-waiting notifications from the active PBX.
// Build a new request to the registered device, without forwarding credentials.
func (s *Server) officeNotify(req *sip.Request, tx sip.ServerTransaction) {
	l, t := s.officeReturn(req)
	if l == nil || t == nil {
		respond(req, tx, 403, "Forbidden")
		return
	}
	event := req.GetHeader("Event")
	if event == nil || !strings.EqualFold(event.Value(), "message-summary") || len(req.Body()) > 8192 {
		respond(req, tx, 489, "Bad Event")
		return
	}
	b := l.active()
	if b == nil {
		respond(req, tx, 480, "Unavailable")
		return
	}
	reg, ok := s.lookupRegistration(b.credential)
	if !ok {
		respond(req, tx, 480, "Unavailable")
		return
	}
	uri, err := flowURI(reg.contact.User, reg.source, reg.transport)
	if err != nil {
		respond(req, tx, 480, "Unavailable")
		return
	}
	msg := sip.NewRequest(sip.NOTIFY, uri)
	msg.SetDestination(reg.source)
	msg.SetTransport(dialogTransport(reg.transport))
	msg.AppendHeader(&sip.ToHeader{Address: s.localIdentity(l.line.Extension)})
	ua := s.phoneDialogs(reg.transport)
	msg.AppendHeader(sip.HeaderClone(&ua.ContactHDR))
	for _, name := range []string{"Event", "Subscription-State", "Content-Type"} {
		if h := req.GetHeader(name); h != nil {
			msg.AppendHeader(sip.HeaderClone(h))
		}
	}
	msg.SetBody(req.Body())
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	res, err := ua.Client.Do(ctx, msg)
	if err != nil || res.Source() != reg.source {
		respond(req, tx, 504, "Notification Failed")
		return
	}
	respond(req, tx, res.StatusCode, res.Reason)
}
