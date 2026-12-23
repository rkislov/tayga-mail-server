package sipserver

import (
	"context"
	"crypto/hmac"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
)

const webSIPHeader = "X-Tayga-Internal-Phone"
const webCallWaitingHeader = "X-Tayga-Call-Waiting"
const webVideoPeerHeader = "X-Tayga-Web-Video-Peer"

func (peer callPeer) addWebHeaders(req *sip.Request) {
	if peer.webKey == "" {
		return
	}
	req.AppendHeader(sip.NewHeader(webSIPHeader, peer.webKey))
	if peer.waiting {
		req.AppendHeader(sip.NewHeader(webCallWaitingHeader, "1"))
	}
}

const webLease = 75 * time.Second

var (
	ErrWebUnavailable = errors.New("web phone or extension is unavailable")
	ErrWebConflict    = errors.New("another browser session or call is already active")
	ErrWebRequest     = errors.New("invalid web phone request")
)

type WebRequest struct {
	HDVoice        bool   `json:"hd_voice,omitempty"`
	AcceptTransfer bool   `json:"accept_transfer,omitempty"`
	Action         string `json:"action"`
	Session        string `json:"session"`
	CallID         string `json:"call_id"`
	Number         string `json:"number"`
	Offer          string `json:"offer"`
	Digit          string `json:"digit"`
}

type WebState struct {
	SIPRegistered bool          `json:"sip_registered"`
	WebRegistered bool          `json:"web_registered"`
	Transfer      bool          `json:"transfer,omitempty"`
	Available     bool          `json:"available"`
	Session       string        `json:"session,omitempty"`
	Extension     string        `json:"extension,omitempty"`
	Answer        string        `json:"answer,omitempty"`
	Call          *WebCallState `json:"call,omitempty"`
	Waiting       *WebCallState `json:"waiting,omitempty"`
}

type WebCallState struct {
	ID        string `json:"id"`
	Direction string `json:"direction"`
	Number    string `json:"number"`
	Name      string `json:"name,omitempty"`
	State     string `json:"state"`
	Status    int    `json:"sip_status,omitempty"`
	VideoRoom string `json:"video_room,omitempty"`
	VideoPeer string `json:"-"`
}

// Each leg receives the room ID derived from its common call ID and the
// opposite authenticated account. These headers stay on local SIP legs.
func (c *WebCallState) setVideoPeer(header sip.Header) {
	if header == nil {
		return
	}
	callID, userID, found := strings.Cut(header.Value(), ";")
	id, err := uuid.Parse(callID)
	peer, peerErr := uuid.Parse(userID)
	if found && err == nil && peerErr == nil && id != uuid.Nil && peer != uuid.Nil {
		c.VideoRoom, c.VideoPeer = "tms-"+strings.ReplaceAll(id.String(), "-", ""), peer.String()
	}
}

// The web phone is a private SIP user agent on an ephemeral socket. A short
// lease and a server-only key bind it to one authenticated Tayga user session.
type webPhone struct {
	s                                         *Server
	ctx                                       context.Context
	cancel                                    context.CancelFunc
	ua                                        *sipgo.UserAgent
	dialogs                                   sipgo.DialogUA
	conn                                      net.PacketConn
	server                                    *sipgo.Server
	ready                                     chan struct{}
	userID, tenantID, credentialID, extension string
	key, session, source                      string
	expires                                   atomic.Int64
	mu                                        sync.Mutex
	call, waiting                             *webCall
	closing                                   bool
	jobs                                      sync.WaitGroup
}

type webCall struct {
	redirect  chan string
	referring bool
	WebCallState
	ctx         context.Context
	cancel      context.CancelFunc
	accept      chan *webMedia
	remoteEnded atomic.Bool
	in          *sipgo.DialogServerSession // protected by the phone mutex
	out         *sipgo.DialogClientSession
}

func (s *Server) WebPhone(ctx context.Context, user *storage.User, req WebRequest) (WebState, error) {
	if !user.Enabled || user.AuthSource == "resource" || !storage.ServiceAllowed(ctx, s.store, user, "sip") {
		return WebState{}, nil
	}
	account, err := s.store.GetSIPExtension(ctx, user.ID)
	if errors.Is(err, storage.ErrNotFound) {
		return WebState{}, nil
	}
	if err != nil {
		return WebState{}, err
	}
	if account.TenantID != user.TenantID {
		return WebState{}, ErrWebUnavailable
	}
	// A SIP handset and a browser can be registered independently. Never
	// expose another browser's session, calls or the handset's contact URI.
	var result WebState
	if req.Action == "status" && req.Session == "" {
		result = WebState{Available: s.webRTC != nil, Extension: account.Number}
	} else if s.webRTC == nil {
		return WebState{}, nil
	} else {
		result, err = s.webPhoneAction(ctx, account, req)
		if err != nil {
			return WebState{}, err
		}
	}
	_, result.SIPRegistered = s.lookupRegistration(account.CredentialID)
	result.WebRegistered = s.webDestination(account) != nil
	return result, nil
}

func (s *Server) webPhoneAction(ctx context.Context, account *storage.SIPExtension, req WebRequest) (WebState, error) {
	if req.Action == "start" {
		p, err := s.startWebPhone(account, req.AcceptTransfer)
		if err != nil {
			return WebState{}, err
		}
		if line := s.officeLine(account); line != nil {
			line.mu.Lock()
			err = line.bind(s, account.CredentialID, defaultExpiry)
			line.mu.Unlock()
			if err != nil {
				p.cancel()
				return WebState{}, ErrWebUnavailable
			}
		}
		return p.state(), nil
	}
	s.mu.Lock()
	p := s.webPhones[account.UserID]
	s.mu.Unlock()
	if p == nil || p.session != req.Session || p.credentialID != account.CredentialID || !p.online() {
		return WebState{}, ErrWebUnavailable
	}
	p.renew()
	switch req.Action {
	case "status":
		return p.state(), nil
	case "stop":
		p.cancel()
		return WebState{Available: true, Extension: p.extension}, nil
	case "dial":
		return p.dial(ctx, req)
	case "transfer":
		return p.transfer(ctx, req)
	case "answer", "hangup", "dtmf":
		return p.control(ctx, req)
	default:
		return WebState{}, ErrWebRequest
	}
}

func (s *Server) startWebPhone(account *storage.SIPExtension, acceptTransfer bool) (*webPhone, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.ctx.Err() != nil {
		return nil, ErrWebUnavailable
	}
	if old := s.webPhones[account.UserID]; old != nil {
		if old.credentialID == account.CredentialID && old.online() {
			return nil, ErrWebConflict
		}
		old.cancel()
	}
	conn, err := net.ListenPacket("udp4", net.JoinHostPort(s.addr.Addr().String(), "0"))
	if err != nil {
		return nil, err
	}
	ua, err := sipgo.NewUA(sipgo.WithUserAgent("Tayga Web Phone"), sipgo.WithUserAgentHostname(s.addr.Addr().String()))
	if err != nil {
		conn.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(s.ctx)
	p := &webPhone{s: s, ctx: ctx, cancel: cancel, ua: ua, conn: conn, userID: account.UserID, tenantID: account.TenantID, credentialID: account.CredentialID, extension: account.Number,
		key: storage.NewID(), session: storage.NewID(), source: conn.LocalAddr().String(), ready: make(chan struct{})}
	client, err := sipgo.NewClient(ua, sipgo.WithClientAddr(p.source), sipgo.WithClientConnectionAddr(p.source), sipgo.WithClientNAT())
	if err != nil {
		cancel()
		ua.Close()
		conn.Close()
		return nil, err
	}
	uri, err := sourceURI(p.extension, p.source)
	if err != nil {
		cancel()
		ua.Close()
		conn.Close()
		return nil, err
	}
	p.dialogs = sipgo.DialogUA{Client: client, RewriteContact: true, ContactHDR: sip.ContactHeader{Address: uri}}
	p.server, err = sipgo.NewServer(ua)
	if err != nil {
		cancel()
		ua.Close()
		conn.Close()
		return nil, err
	}
	p.server.OnInvite(p.incoming)
	p.server.OnAck(p.ack)
	p.server.OnBye(p.bye)
	if acceptTransfer {
		p.server.OnRefer(p.receiveTransfer)
	} else {
		p.server.OnRefer(func(req *sip.Request, tx sip.ServerTransaction) { respond(req, tx, 603, "Transfer disabled") })
	}
	p.renew()
	s.webPhones[p.userID], s.webSources[p.source] = p, p
	s.handlers.Go(p.run)
	return p, nil
}

func (p *webPhone) run() {
	defer p.s.trackDirectoryUsers(p.cancel, p.userID)()
	listener := &sipListener{PacketConn: p.conn, ready: p.ready}
	done := make(chan struct{})
	go func() { defer close(done); _ = p.server.ServeUDP(listener) }()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for p.online() {
		select {
		case <-p.ctx.Done():
		case <-done:
			p.cancel()
		case <-ticker.C:
		}
	}
	p.cancel()
	p.mu.Lock()
	p.closing = true
	p.mu.Unlock()
	p.s.mu.Lock()
	if p.s.webPhones[p.userID] == p {
		delete(p.s.webPhones, p.userID)
	}
	delete(p.s.webSources, p.source)
	p.s.mu.Unlock()
	if line := p.s.office[officeKey{p.tenantID, p.extension}]; line != nil {
		line.renew(p.s)
	}
	p.jobs.Wait()
	p.conn.Close()
	<-done
	p.ua.Close()
}

func (p *webPhone) renew() { p.expires.Store(time.Now().Add(webLease).UnixNano()) }
func (p *webPhone) online() bool {
	return p.ctx.Err() == nil && time.Now().UnixNano() < p.expires.Load()
}

func (p *webPhone) state() WebState {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := WebState{Transfer: true, Available: true, Session: p.session, Extension: p.extension}
	if p.call != nil {
		call := p.call.WebCallState
		state.Call = &call
	}
	if p.waiting != nil {
		call := p.waiting.WebCallState
		state.Waiting = &call
	}
	return state
}

func (s *Server) webDestination(a *storage.SIPExtension) *webPhone {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.webPhones[a.UserID]
	if p != nil && p.credentialID == a.CredentialID && p.online() {
		return p
	}
	return nil
}

func (s *Server) webCaller(req *sip.Request) (*storage.SIPExtension, bool) {
	s.mu.Lock()
	p := s.webSources[req.Source()]
	s.mu.Unlock()
	if p == nil {
		return nil, false
	}
	h := req.GetHeader(webSIPHeader)
	if h == nil || !hmac.Equal([]byte(h.Value()), []byte(p.key)) || !p.online() {
		return nil, true
	}
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	user, err := s.store.GetUserByID(ctx, p.userID)
	if err != nil || !user.Enabled || user.AuthSource == "resource" || !s.localURI(req.Recipient, user) || !storage.ServiceAllowed(ctx, s.store, user, "sip") {
		return nil, true
	}
	a, err := s.store.GetSIPExtension(ctx, p.userID)
	if err != nil || a.CredentialID != p.credentialID || a.TenantID != user.TenantID || a.Number != req.From().Address.User {
		return nil, true
	}
	return a, true
}

func (p *webPhone) newCall(direction, number, name, state string, allowWaiting bool) (*webCall, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing || !p.online() {
		return nil, ErrWebUnavailable
	}
	occupied := p.call != nil && p.call.State != "ended"
	if occupied && (!allowWaiting || p.call.State != "active" || p.waiting != nil) {
		return nil, ErrWebConflict
	}
	ctx, cancel := context.WithCancel(p.ctx)
	c := &webCall{redirect: make(chan string, 1), WebCallState: WebCallState{ID: storage.NewID(), Direction: direction, Number: number, Name: name, State: state}, ctx: ctx, cancel: cancel, accept: make(chan *webMedia)}
	if occupied {
		p.waiting = c
	} else {
		p.call = c
	}
	return c, nil
}

func (p *webPhone) update(c *webCall, state string, status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.call != c && p.waiting != c {
		return
	}
	c.State, c.Status = state, status
	if state == "ended" {
		if p.call == c && p.waiting != nil {
			p.call, p.waiting = p.waiting, nil
		} else if p.waiting == c {
			p.waiting = nil
		}
	}
}

func (p *webPhone) dial(ctx context.Context, req WebRequest) (WebState, error) {
	if !webDialNumber(req.Number) {
		return WebState{}, ErrWebRequest
	}
	c, err := p.newCall("outbound", req.Number, p.s.phoneName(p.tenantID, p.userID, "", req.Number), "dialing", false)
	if err != nil {
		return WebState{}, err
	}
	m, answer, err := p.s.webRTC.answer(ctx, p.s.addr.Addr(), req.Offer, req.HDVoice, c.cancel)
	if err != nil {
		c.cancel()
		p.update(c, "ended", 488)
		return WebState{}, err
	}
	p.mu.Lock()
	if p.closing || c.ctx.Err() != nil {
		p.mu.Unlock()
		m.close()
		p.update(c, "ended", 487)
		return WebState{}, ErrWebUnavailable
	}
	p.jobs.Go(func() { p.outgoing(c, m) })
	p.mu.Unlock()
	state := p.state()
	state.Answer = answer
	return state, nil
}

func webDialNumber(n string) bool {
	if len(n) == 0 || len(n) > 25 {
		return false
	}
	for i, c := range n {
		if !(c >= '0' && c <= '9' || i == 0 && (c == '+' || c == '*')) {
			return false
		}
	}
	return n != "+" && n != "*"
}

func (p *webPhone) control(ctx context.Context, req WebRequest) (WebState, error) {
	p.mu.Lock()
	c := p.call
	if p.waiting != nil && p.waiting.ID == req.CallID {
		c = p.waiting
	}
	if c == nil || c.ID != req.CallID {
		p.mu.Unlock()
		return WebState{}, ErrWebConflict
	}
	if req.Action == "dtmf" {
		out := c.out
		if c.referring || c.State != "active" || out == nil || len(req.Digit) != 1 || !strings.Contains("0123456789*#", req.Digit) {
			p.mu.Unlock()
			return WebState{}, ErrWebRequest
		}
		p.mu.Unlock()
		message := sip.NewRequest(sip.INFO, out.InviteResponse.Contact().Address)
		message.AppendHeader(sip.NewHeader("Content-Type", "application/dtmf-relay"))
		message.SetBody([]byte("Signal=" + req.Digit + "\r\nDuration=160\r\n"))
		res, err := out.Do(ctx, message)
		if err != nil || res == nil || !res.IsSuccess() {
			return WebState{}, ErrWebConflict
		}
		return p.state(), nil
	}
	if req.Action == "hangup" {
		p.mu.Unlock()
		c.cancel()
		return p.state(), nil
	}
	if c.State != "ringing" || c.Direction != "inbound" {
		p.mu.Unlock()
		return WebState{}, ErrWebConflict
	}
	c.State = "connecting"
	p.mu.Unlock()
	m, answer, err := p.s.webRTC.answer(ctx, p.s.addr.Addr(), req.Offer, req.HDVoice, c.cancel)
	if err != nil {
		p.mu.Lock()
		if c.State == "connecting" {
			c.State = "ringing"
		}
		p.mu.Unlock()
		return WebState{}, err
	}
	select {
	case c.accept <- m:
		state := p.state()
		state.Answer = answer
		return state, nil
	case <-c.ctx.Done():
		m.close()
		return WebState{}, ErrWebConflict
	case <-ctx.Done():
		m.close()
		c.cancel()
		return WebState{}, ctx.Err()
	}
}
