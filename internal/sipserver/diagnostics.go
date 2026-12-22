package sipserver

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
)

const diagnosticCallCapacity = 512
const diagnosticCallLimit = 50

type diagnostics struct {
	mu       sync.Mutex
	calls    [diagnosticCallCapacity]*callDiagnostic
	next     int
	profiles map[string]profileDelivery
}

type SIPDiagnostics struct {
	Phones     []PhoneDiagnostic `json:"phones"`
	Trunks     []TrunkDiagnostic `json:"trunks"`
	Calls      []CallDiagnostic  `json:"calls"`
	TLS        bool              `json:"tls"`
	TLSExpires *time.Time        `json:"tls_expires_at,omitempty"`
}

type RegistrarDiagnostic struct {
	Domain    string     `json:"domain"`
	Transport string     `json:"transport"`
	Peer      string     `json:"peer,omitempty"`
	Until     *time.Time `json:"until,omitempty"`
}

type PhoneDiagnostic struct {
	Registrar    *RegistrarDiagnostic `json:"registrar,omitempty"`
	Extension    string               `json:"extension"`
	Name         string               `json:"name"`
	Registration *phoneRegistration   `json:"registration,omitempty"`
	WebUntil     *time.Time           `json:"web_until,omitempty"`
	Profiles     []ProfileDiagnostic  `json:"profiles,omitempty"`
}

type phoneRegistration struct {
	Transport string    `json:"transport"`
	Source    string    `json:"source"`
	Updated   time.Time `json:"updated_at"`
	Expires   time.Time `json:"expires_at"`
}

type ProfileDiagnostic struct {
	MAC     string    `json:"mac"`
	Profile string    `json:"profile"`
	At      time.Time `json:"at"`
}

type profileDelivery struct {
	ProfileDiagnostic
	tenantID, userID string
}

type CallDiagnostic struct {
	CallID      string               `json:"call_id"`
	PeerCallIDs []string             `json:"peer_call_ids,omitempty"`
	Caller      string               `json:"caller"`
	Dialed      string               `json:"dialed"`
	Target      string               `json:"target,omitempty"`
	Transport   string               `json:"transport"`
	Direction   string               `json:"direction"`
	Route       string               `json:"route,omitempty"`
	Trunk       string               `json:"trunk,omitempty"`
	Prefix      string               `json:"prefix,omitempty"`
	Rule        int                  `json:"rule,omitempty"`
	Problem     string               `json:"problem,omitempty"`
	Started     time.Time            `json:"started_at"`
	Ended       *time.Time           `json:"ended_at,omitempty"`
	Responses   []DiagnosticResponse `json:"responses"`
	Media       []MediaDiagnostic    `json:"media,omitempty"`
}

type DiagnosticResponse struct {
	Side string    `json:"side"`
	Code int       `json:"code"`
	At   time.Time `json:"at"`
}

type callDiagnostic struct {
	CallDiagnostic
	tenantID string
	media    *diagnosticMedia
}

type diagnosticTransaction struct {
	sip.ServerTransaction
	owner    *diagnostics
	call     *callDiagnostic
	server   *Server
	domainID string
}

func (s *Server) traceInvite(req *sip.Request, tx sip.ServerTransaction, scope routingScope, caller, dialed, direction, transport string) *diagnosticTransaction {
	call := &callDiagnostic{tenantID: scope.tenantID, CallDiagnostic: CallDiagnostic{
		CallID: diagnosticCallID(req.CallID().Value()), Caller: caller, Dialed: diagnosticNumber(dialed),
		Direction: direction, Transport: transport, Started: time.Now(), Responses: []DiagnosticResponse{},
	}}
	d := &s.diagnostics
	d.mu.Lock()
	d.calls[d.next] = call
	d.next = (d.next + 1) % len(d.calls)
	d.mu.Unlock()
	wrapped := &diagnosticTransaction{ServerTransaction: tx, owner: d, call: call, server: s, domainID: scope.domainID}
	tx.OnCancel(func(*sip.Request) { wrapped.addResponse("caller", 487) })
	return wrapped
}

func diagnosticCallID(value string) string {
	if len(value) > 256 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return ""
	}
	return value
}

func diagnosticNumber(value string) string {
	if len(value) > 32 || strings.IndexFunc(value, func(r rune) bool {
		return (r < '0' || r > '9') && r != '+' && r != '*' && r != '#'
	}) >= 0 {
		return ""
	}
	return value
}

func (t *diagnosticTransaction) Respond(res *sip.Response) error {
	err := t.ServerTransaction.Respond(res)
	if err == nil {
		t.addResponse("caller", res.StatusCode)
	}
	return err
}

func traceAnswerTime(tx sip.ServerTransaction) time.Time {
	if t, ok := tx.(*diagnosticTransaction); ok {
		t.owner.mu.Lock()
		defer t.owner.mu.Unlock()
		for _, response := range t.call.Responses {
			if response.Side == "caller" && response.Code == 200 {
				return response.At
			}
		}
	}
	return time.Time{}
}

func (t *diagnosticTransaction) addResponse(side string, code int) {
	t.owner.mu.Lock()
	defer t.owner.mu.Unlock()
	responses := t.call.Responses
	if len(responses) > 0 && responses[len(responses)-1].Code == code && responses[len(responses)-1].Side == side {
		return
	}
	if len(responses) >= 24 {
		copy(responses, responses[1:])
		responses = responses[:len(responses)-1]
	}
	t.call.Responses = append(responses, DiagnosticResponse{Side: side, Code: code, At: time.Now()})
}

func (t *diagnosticTransaction) finish() {
	now := time.Now()
	t.owner.mu.Lock()
	t.call.Ended = &now
	record := t.call.snapshot()
	t.owner.mu.Unlock()
	raw, err := json.Marshal(record)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err = t.server.store.SaveSIPCallLog(ctx, storage.SIPCallLogRecord{
			TenantID: t.call.tenantID, DomainID: t.domainID, Direction: record.Direction, StartedMS: record.Started.UnixMilli(),
			Search:   strings.Join(append([]string{record.CallID, record.Caller, record.Dialed, record.Target, record.Trunk}, record.PeerCallIDs...), " "),
			Document: string(raw),
		})
	}
	if err != nil {
		t.server.log.Warn("cannot persist SIP call diagnostics", "error", err)
	}
}

// snapshot is used while holding diagnostics.mu.
func (call *callDiagnostic) snapshot() CallDiagnostic {
	detail := call.CallDiagnostic
	detail.Responses = append([]DiagnosticResponse{}, call.Responses...)
	detail.PeerCallIDs = slices.Clone(call.PeerCallIDs)
	detail.Media = call.media.snapshot()
	return detail
}

func traceRoute(tx sip.ServerTransaction, route, target, trunk string) {
	if t, ok := tx.(*diagnosticTransaction); ok {
		t.owner.mu.Lock()
		t.call.Route = route
		if route == "registrar" && t.call.Direction == "internal" {
			t.call.Direction = "outbound"
		}
		if target != "" {
			t.call.Target = diagnosticNumber(target)
		}
		if trunk != "" {
			t.call.Trunk = trunk
		}
		t.owner.mu.Unlock()
	}
}

func traceOutboundRoute(tx sip.ServerTransaction, route outboundDestination) {
	if t, ok := tx.(*diagnosticTransaction); ok {
		t.owner.mu.Lock()
		defer t.owner.mu.Unlock()
		t.call.Direction, t.call.Prefix, t.call.Rule = "outbound", route.prefix, route.rule
		t.call.Route = "external_forbidden"
		if route.trunk != nil {
			t.call.Trunk, t.call.Target, t.call.Route = route.trunk.name, route.number, "trunk_prefix"
			if route.rule > 0 {
				t.call.Route = "dialplan"
			}
		}
	}
}

func traceProblem(tx sip.ServerTransaction, problem string) {
	if t, ok := tx.(*diagnosticTransaction); ok {
		t.owner.mu.Lock()
		t.call.Problem = problem
		t.owner.mu.Unlock()
	}
}

func tracePeerCallID(tx sip.ServerTransaction, h *sip.CallIDHeader) {
	if t, ok := tx.(*diagnosticTransaction); ok && h != nil {
		id := diagnosticCallID(h.Value())
		t.owner.mu.Lock()
		defer t.owner.mu.Unlock()
		if id != "" && len(t.call.PeerCallIDs) < 16 && !slices.Contains(t.call.PeerCallIDs, id) {
			t.call.PeerCallIDs = append(t.call.PeerCallIDs, id)
		}
	}
}

func tracePeerResponse(tx sip.ServerTransaction, code int) {
	if t, ok := tx.(*diagnosticTransaction); ok {
		t.addResponse("destination", code)
	}
}

func (d *diagnostics) profileDelivered(user *storage.User, deviceMAC, profile string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.profiles == nil {
		d.profiles = make(map[string]profileDelivery)
	}
	d.profiles[deviceMAC] = profileDelivery{
		tenantID: user.TenantID, userID: user.ID,
		ProfileDiagnostic: ProfileDiagnostic{MAC: deviceMAC, Profile: profile, At: time.Now()},
	}
}

func (s *Server) Diagnostics(ctx context.Context, tenantID, query string) (SIPDiagnostics, error) {
	if _, err := s.store.GetTenantByID(ctx, tenantID); err != nil {
		return SIPDiagnostics{}, err
	}
	extensions, err := s.store.ListSIPExtensions(ctx, tenantID)
	if err != nil {
		return SIPDiagnostics{}, err
	}
	result := SIPDiagnostics{
		Phones: make([]PhoneDiagnostic, 0, len(extensions)), Trunks: []TrunkDiagnostic{},
		Calls: []CallDiagnostic{}, TLS: s.tlsConn != nil,
	}
	if s.tlsExpiry != nil {
		result.TLSExpires = s.tlsExpiry()
	}
	byUser := make(map[string]int, len(extensions))
	now := time.Now()
	s.mu.Lock()
	for _, extension := range extensions {
		item := PhoneDiagnostic{Extension: extension.Extension, Name: extension.Name}
		if l := s.office[officeKey{tenantID, extension.Extension}]; l != nil {
			item.Registrar = &RegistrarDiagnostic{Domain: l.profile.Domain, Transport: l.base.transport}
			if b := l.active(); b != nil && b.credential == extension.CredentialID {
				until := b.expires
				item.Registrar.Peer = b.route.peer.String()
				item.Registrar.Until = &until
			}
		}
		if reg, ok := s.registrations[extension.CredentialID]; ok && now.Before(reg.expires) {
			item.Registration = &phoneRegistration{Transport: reg.transport, Source: reg.source, Updated: reg.refreshed, Expires: reg.expires}
		}
		if p := s.webPhones[extension.UserID]; p != nil && p.credentialID == extension.CredentialID && p.online() {
			until := time.Unix(0, p.expires.Load())
			item.WebUntil = &until
		}
		byUser[extension.UserID] = len(result.Phones)
		result.Phones = append(result.Phones, item)
	}
	for _, trunk := range s.routing.active.Load().trunks {
		if trunk.tenantID == tenantID {
			result.Trunks = append(result.Trunks, s.trunkDiagnostic(trunk))
		}
	}
	s.mu.Unlock()

	d := &s.diagnostics
	d.mu.Lock()
	for _, p := range d.profiles {
		if index, ok := byUser[p.userID]; ok && p.tenantID == tenantID {
			result.Phones[index].Profiles = append(result.Phones[index].Profiles, p.ProfileDiagnostic)
		}
	}
	for offset := 1; offset <= len(d.calls) && len(result.Calls) < diagnosticCallLimit; offset++ {
		call := d.calls[(d.next+len(d.calls)-offset)%len(d.calls)]
		if call == nil || call.tenantID != tenantID || !matchesDiagnosticCall(call, query) {
			continue
		}
		result.Calls = append(result.Calls, call.snapshot())
	}
	d.mu.Unlock()
	for i := range result.Phones {
		slices.SortFunc(result.Phones[i].Profiles, func(a, b ProfileDiagnostic) int { return strings.Compare(a.MAC, b.MAC) })
	}
	return result, nil
}

func matchesDiagnosticCall(call *callDiagnostic, query string) bool {
	if query == "" || call.CallID == query || slices.Contains(call.PeerCallIDs, query) {
		return true
	}
	return diagnosticNumber(query) != "" && (strings.Contains(call.Caller, query) ||
		strings.Contains(call.Dialed, query) || strings.Contains(call.Target, query))
}
