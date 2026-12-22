package sipserver

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

type trunk struct {
	transport        string
	resolver         sipResolver
	name             string
	organization     string
	tenantID         string
	domainID         string
	domainName       string
	peer             netip.AddrPort
	domain           string
	callerID         string
	dialogs          sipgo.DialogUA
	credentials      sipgo.DigestAuth
	register         bool
	inbound          map[string]string
	extensions       map[string]bool
	prefixes         []string
	mediaIP          netip.Addr
	mediaNets        []netip.Prefix
	ports            *mediaPortPool
	backups          []*trunk
	srvDomain        string
	srvAllowed       map[netip.Addr]bool
	srvAutoMedia     bool
	advertise, local netip.AddrPort
}

func (s *Server) openTrunk(cfg config.SIPTrunkConfig, owner storage.SIPRoutingRecord, password string) (*trunk, error) {
	peer, err := netip.ParseAddrPort(cfg.Peer)
	if err != nil {
		return nil, fmt.Errorf("sip.trunk.peer: %w", err)
	}
	advertise := s.addr
	if cfg.Advertise != "" {
		advertise, err = netip.ParseAddrPort(cfg.Advertise)
		if err != nil {
			return nil, fmt.Errorf("sip.trunk.advertise: %w", err)
		}
	}
	if peer == s.addr || peer == advertise {
		return nil, fmt.Errorf("sip.trunk.peer must differ from the Tayga SIP address")
	}
	t := &trunk{resolver: s.sipDNS, name: cfg.Name, organization: owner.TenantName, tenantID: owner.TenantID, domainID: owner.DomainID, domainName: owner.DomainName,
		peer: peer, register: cfg.Register, callerID: cfg.CallerID,
		domain: cfg.Domain, inbound: cfg.Inbound, prefixes: cfg.OutboundPrefixes,
		extensions: make(map[string]bool, len(cfg.OutboundExtensions)), mediaIP: advertise.Addr(),
		srvDomain: cfg.SRVDomain, srvAutoMedia: len(cfg.MediaNetworks) == 0, advertise: advertise, local: s.addr,
		ports: &mediaPortPool{bind: s.addr.Addr(), min: int(cfg.MediaPorts[0]), max: int(cfg.MediaPorts[1])}}
	if cfg.SRVDomain != "" {
		t.srvAllowed = map[netip.Addr]bool{peer.Addr(): true}
		for _, v := range cfg.SRVAddresses {
			ip, e := netip.ParseAddr(v)
			if e != nil {
				return nil, e
			}
			t.srvAllowed[ip] = true
		}
		if t.domain == "" {
			t.domain = cfg.SRVDomain
		}
	}
	if t.domain == "" {
		t.domain = peer.Addr().String()
	}
	if cfg.MediaAdvertise != "" {
		t.mediaIP, err = netip.ParseAddr(cfg.MediaAdvertise)
		if err != nil {
			return nil, fmt.Errorf("sip.trunk.media_advertise: %w", err)
		}
	}
	if len(cfg.MediaNetworks) == 0 {
		t.mediaNets = []netip.Prefix{netip.PrefixFrom(peer.Addr(), 32)}
	}
	for _, value := range cfg.MediaNetworks {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("sip.trunk.media_networks: %w", err)
		}
		t.mediaNets = append(t.mediaNets, prefix)
	}
	for _, extension := range cfg.OutboundExtensions {
		t.extensions[extension] = true
	}
	if cfg.PasswordEnv != "" {
		password = os.Getenv(cfg.PasswordEnv)
		if password == "" {
			return nil, fmt.Errorf("sip.trunk.password_env variable %q is empty", cfg.PasswordEnv)
		}
	}
	t.credentials = sipgo.DigestAuth{Username: cfg.Username, Password: password}
	client, err := sipgo.NewClient(s.ua, sipgo.WithClientAddr(advertise.String()), sipgo.WithClientConnectionAddr(s.addr.String()),
		sipgo.WithClientNAT(), sipgo.WithClientLogger(s.log))
	if err != nil {
		return nil, err
	}
	contactUser := cfg.Username
	if contactUser == "" {
		contactUser = "tayga"
	}
	t.dialogs = sipgo.DialogUA{Client: client, RewriteContact: true, ContactHDR: sip.ContactHeader{
		Address: sip.Uri{User: contactUser, Host: advertise.Addr().String(), Port: int(advertise.Port())}}}
	return t, nil
}

func (t *trunk) accepts(source string) bool { return t != nil && source == t.peer.String() }

func (t *trunk) allowedPrefix(caller *storage.SIPExtension, number string) (string, bool) {
	if t == nil || t.tenantID != caller.TenantID || t.domainID != "" || !t.extensions[caller.Number] {
		return "", false
	}
	for _, prefix := range t.prefixes {
		if strings.HasPrefix(number, prefix) {
			return prefix, true
		}
	}
	return "", false
}

func (t *trunk) remoteURI(number string) sip.Uri {
	return sip.Uri{User: number, Host: t.domain, Port: int(t.peer.Port())}
}

type outboundRule struct {
	rule  config.SIPDialRule
	trunk *trunk
}

type outboundDestination struct {
	trunk          *trunk
	number, prefix string
	rule           int
}

func (s *routingSnapshot) loadDialplan(rules []config.SIPDialRule) {
	for _, rule := range rules {
		for _, t := range s.trunks {
			scope := routingScope{t.tenantID, t.domainID}
			if scope.key() == rule.Tenant && t.name == rule.Trunk {
				s.outboundRules[scope] = append(s.outboundRules[scope], outboundRule{rule, t})
				break
			}
		}
	}
}

func (s *routingSnapshot) dialTrunk(caller *storage.SIPExtension, dialed string) outboundDestination {
	rules, explicit := s.outboundRules[routingScope{caller.TenantID, caller.DomainID}]
	if !explicit {
		rules, explicit = s.outboundRules[routingScope{tenantID: caller.TenantID}]
	}
	if explicit {
		for i, entry := range rules {
			if number, match := entry.rule.Destination(caller.Number, dialed); match {
				if config.IsSIPTrunkNumber(number) {
					return outboundDestination{trunk: entry.trunk, number: number, prefix: entry.rule.Prefix, rule: i + 1}
				}
				return outboundDestination{prefix: entry.rule.Prefix, rule: i + 1}
			}
		}
		return outboundDestination{}
	}
	if config.IsSIPTrunkNumber(dialed) {
		for _, t := range s.trunks {
			if prefix, ok := t.allowedPrefix(caller, dialed); ok {
				return outboundDestination{trunk: t, number: dialed, prefix: prefix}
			}
		}
	}
	return outboundDestination{}
}

func (s *Server) outgoingTrunkCall(req *sip.Request, tx sip.ServerTransaction, routes *routingSnapshot, caller *storage.SIPExtension, dialed string) {
	destination := routes.dialTrunk(caller, dialed)
	traceOutboundRoute(tx, destination)
	t, number := destination.trunk, destination.number
	if t == nil {
		respond(req, tx, 403, "External Dialing Forbidden")
		return
	}
	uri := t.remoteURI(number)
	record := storage.SIPCall{TenantID: caller.TenantID, CallerID: caller.UserID,
		CallerExtension: caller.Number, CalleeExtension: number, Direction: "outbound", Trunk: t.name}
	s.placeCall(req, tx, record, t.remoteURI(t.callerID), callPeer{uri: uri, identity: uri, source: t.peer.String(), carrier: true, trunk: t})
}

func (s *routingSnapshot) incomingRoute(req *sip.Request) (*trunk, string, string, bool) {
	known := false
	did := e164(req.Recipient.User)
	for _, t := range s.trunks {
		if t.accepts(req.Source()) {
			known = true
			if ext := t.inbound[did]; ext != "" {
				return t, did, ext, true
			}
		}
	}
	if known {
		// Some providers send requests to the registered Contact with the DID in To.
		for _, t := range s.trunks {
			if t.accepts(req.Source()) && t.register && req.Recipient.User == t.credentials.Username {
				did = e164(req.To().Address.User)
				if ext := t.inbound[did]; ext != "" {
					return t, did, ext, true
				}
			}
		}
	}
	return nil, "", "", known
}

// An unmatched DID can be shown only when the peer identifies one organization.
func (s *routingSnapshot) inboundOwner(source string) (owner routingScope, trunkName string) {
	for _, trunk := range s.trunks {
		if !trunk.accepts(source) {
			continue
		}
		if owner.tenantID == "" {
			owner, trunkName = routingScope{trunk.tenantID, trunk.domainID}, trunk.name
		} else if owner.tenantID != trunk.tenantID {
			return routingScope{}, ""
		} else {
			if owner.domainID != trunk.domainID {
				owner.domainID = ""
			}
			trunkName = ""
		}
	}
	return owner, trunkName
}

func (s *Server) incomingTrunkCall(req *sip.Request, tx sip.ServerTransaction, t *trunk, did, extension string) {
	number := t.callerNumber(req)
	if t.transport == "" && t.domainID == "" && s.findVoiceRoute(req, tx, t.tenantID, "", number, extension, did, t) {
		return
	}
	callee := s.resolveExtension(req, tx, routingScope{t.tenantID, t.domainID}, extension)
	if callee == nil {
		return
	}
	record := storage.SIPCall{TenantID: callee.TenantID, CalleeID: callee.UserID,
		CallerExtension: number, CalleeExtension: callee.Number, Direction: "inbound", DID: did, Trunk: t.name}
	peer := s.phonePeer(callee)
	peer.trunk = t
	s.placeCall(req, tx, record, s.localIdentity(number), peer)
}

func (t *trunk) callerNumber(req *sip.Request) string {
	n := trunkCallerNumber(req)
	if t.transport != "" && n != "anonymous" && validExtension(req.From().Address.User) {
		return req.From().Address.User
	}
	return n
}
func trunkCallerNumber(req *sip.Request) string {
	number := e164(req.From().Address.User)
	if privacy := req.GetHeader("Privacy"); privacy != nil {
		for _, token := range strings.Split(privacy.Value(), ";") {
			if strings.EqualFold(strings.TrimSpace(token), "id") {
				number = ""
				break
			}
		}
	}
	if number == "" {
		number = "anonymous"
	}
	return number
}

func e164(number string) string {
	if number != "" && number[0] != '+' {
		number = "+" + number
	}
	if !config.IsSIPTrunkNumber(number) {
		return ""
	}
	return number
}

func (s *Server) refreshTrunkRegistration(lifecycle context.Context, t *trunk, observation *trunkObservation) {
	callID := storage.NewID()
	fromTag := storage.NewID()
	expiry := 300
	var seq uint32 = 1
	for lifecycle.Err() == nil {
		started := time.Now()
		ctx, cancel := context.WithTimeout(lifecycle, 8*time.Second)
		res, err := t.sendRegistration(ctx, callID, fromTag, seq, expiry)
		cancel()
		seq += 2 // A Digest retry consumes a second CSeq.
		if lifecycle.Err() != nil {
			return
		}
		delay := 15 * time.Second
		check := &trunkCheck{At: time.Now(), DurationMS: time.Since(started).Milliseconds()}
		var validUntil *time.Time
		if err == nil {
			check.Status = res.StatusCode
		}
		switch {
		case err != nil:
			check.Problem = "no_response"
			s.log.Warn("SIP trunk registration did not receive a valid response", "tenant", t.organization, "trunk", t.name, "peer", t.peer)
		case res.IsSuccess():
			registeredFor := expiration(res.GetHeader("Expires"), expiry)
			if contact := res.Contact(); contact != nil {
				if value, ok := contact.Params.Get("expires"); ok {
					registeredFor = expiration(sip.NewHeader("Expires", value), registeredFor)
				}
			}
			delay = time.Duration(max(1, registeredFor*3/4)) * time.Second
			until := check.At.Add(time.Duration(registeredFor) * time.Second)
			validUntil = &until
			s.log.Debug("SIP trunk registered", "tenant", t.organization, "trunk", t.name, "peer", t.peer, "refresh_in", delay)
		case res.StatusCode == 423: // Interval Too Brief
			if minimum := expiration(res.GetHeader("Min-Expires"), 0); minimum > expiry {
				expiry, delay = minimum, time.Second
			}
		default:
			s.log.Warn("SIP trunk registration rejected", "tenant", t.organization, "trunk", t.name, "peer", t.peer, "status", res.StatusCode)
		}
		s.mu.Lock()
		observation.registration = check
		if validUntil != nil {
			observation.registeredUntil = validUntil
		}
		s.mu.Unlock()
		timer := time.NewTimer(delay)
		select {
		case <-lifecycle.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (t *trunk) sendRegistration(ctx context.Context, callID, fromTag string, seq uint32, expiry int) (*sip.Response, error) {
	req := sip.NewRequest(sip.REGISTER, t.remoteURI(""))
	aor := sip.Uri{User: t.credentials.Username, Host: t.domain}
	from := &sip.FromHeader{Address: aor, Params: sip.NewParams()}
	from.Params.Add("tag", fromTag)
	id := sip.CallIDHeader(callID)
	req.AppendHeader(from)
	req.AppendHeader(&sip.ToHeader{Address: aor})
	req.AppendHeader(&id)
	req.AppendHeader(&sip.CSeqHeader{SeqNo: seq, MethodName: sip.REGISTER})
	req.AppendHeader(sip.HeaderClone(&t.dialogs.ContactHDR))
	req.AppendHeader(sip.NewHeader("Expires", strconv.Itoa(expiry)))
	req.SetTransport(dialogTransport(t.transport))
	req.SetDestination(t.peer.String())
	res, err := t.dialogs.Client.Do(ctx, req)
	if err == nil && res != nil && t.accepts(res.Source()) && (res.StatusCode == sip.StatusUnauthorized || res.StatusCode == sip.StatusProxyAuthRequired) {
		res, err = t.dialogs.Client.DoDigestAuth(ctx, req, res, t.credentials)
	}
	if err == nil && (res == nil || !t.accepts(res.Source())) {
		return nil, fmt.Errorf("unexpected registration response source")
	}
	return res, err
}

func expiration(header sip.Header, fallback int) int {
	if header != nil {
		if value, err := strconv.Atoi(header.Value()); err == nil && value >= 1 && value <= 86400 {
			return value
		}
	}
	return fallback
}
