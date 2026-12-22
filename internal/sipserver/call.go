package sipserver

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
)

type bridge struct {
	ended chan bool // true when the originating phone sent BYE
	once  sync.Once
}

type callLeg struct {
	source       string
	transport    string
	bridge       *bridge
	incoming     *sipgo.DialogServerSession
	outgoing     *sipgo.DialogClientSession
	digits       chan byte
	tenantID     string
	transferUser string
	forward      func(context.Context, sip.RequestMethod, ...sip.Header) (*sip.Response, error)
}

type callPeer struct {
	uri       sip.Uri
	identity  sip.Uri
	source    string
	transport string
	carrier   bool
	hasBackup bool
	dnd       bool
	trunk     *trunk
	webKey    string
	waiting   bool
	voice     *tenantVoice
	line      *storage.SIPExtension
}

func (s *Server) invite(req *sip.Request, tx sip.ServerTransaction) {
	if req.To().Params.Has("tag") {
		respond(req, tx, 488, "Media Renegotiation Unsupported")
		return
	}
	routes := s.routing.active.Load()
	if l, t := s.officeReturn(req); l != nil {
		trace := s.traceInvite(req, tx, routingScope{tenantID: t.tenantID}, t.callerNumber(req), l.line.Username, "inbound", req.Transport())
		defer trace.finish()
		traceRoute(trace, "registrar", l.line.Extension, t.name)
		if validOffer(req, trace) {
			s.incomingTrunkCall(req, trace, t, l.line.Username, l.line.Extension)
		}
		return
	}
	if t, did, ext, known := routes.incomingRoute(req); known && req.Transport() == "UDP" {
		if t == nil {
			if owner, name := routes.inboundOwner(req.Source()); owner.tenantID != "" {
				did := e164(req.Recipient.User)
				if did == "" {
					did = e164(req.To().Address.User)
				}
				trace := s.traceInvite(req, tx, owner, trunkCallerNumber(req), did, "inbound", req.Transport())
				defer trace.finish()
				traceRoute(trace, "unknown_did", "", name)
				tx = trace
			}
			respond(req, tx, 404, "Unknown DID")
		} else {
			trace := s.traceInvite(req, tx, routingScope{t.tenantID, t.domainID}, trunkCallerNumber(req), did, "inbound", req.Transport())
			defer trace.finish()
			traceRoute(trace, "did", ext, t.name)
			if validOffer(req, trace) {
				s.incomingTrunkCall(req, trace, t, did, ext)
			}
		}
		return
	}
	if caller, web := s.webCaller(req); web && req.Transport() == "UDP" {
		if caller == nil {
			respond(req, tx, 403, "Forbidden")
			return
		}
		trace := s.traceInvite(req, tx, routingScope{caller.TenantID, caller.DomainID}, caller.Number, req.Recipient.User, "internal", "WebRTC")
		defer trace.finish()
		if validOffer(req, trace) {
			s.dial(req, trace, routes, caller)
		}
		return
	}
	user, caller := s.authorize(req, tx)
	if user == nil {
		return
	}
	trace := s.traceInvite(req, tx, routingScope{caller.TenantID, caller.DomainID}, caller.Number, req.Recipient.User, "internal", req.Transport())
	defer trace.finish()
	from, registered := s.lookupRegistration(caller.CredentialID)
	if !registered || from.source != req.Source() || from.transport != req.Transport() || req.From().Address.User != caller.Number ||
		!s.localURI(req.From().Address, user) || !s.localURI(req.Recipient, user) {
		traceProblem(trace, "registration_mismatch")
		respond(req, trace, 403, "Forbidden")
		return
	}
	if !validOffer(req, trace) {
		return
	}
	s.dial(req, trace, routes, caller)
}

func (s *Server) dial(req *sip.Request, tx sip.ServerTransaction, routes *routingSnapshot, caller *storage.SIPExtension) {
	voice := routes.voice[caller.TenantID]
	if s.serveTimeService(req, tx, voice, caller) || s.queueCode(req, tx, caller) || s.serveDialService(req, tx, voice, caller) {
		return
	}
	number := req.Recipient.User
	switch {
	case validExtension(number):
		if s.findVoiceRoute(req, tx, caller.TenantID, caller.UserID, caller.Number, number, "", nil) {
			return
		}
		if s.dialOffice(req, tx, caller, number) {
			return
		}
		traceRoute(tx, "extension", number, "")
		s.callExtension(req, tx, caller, number)
	case strings.HasPrefix(number, "*"):
		traceProblem(tx, "destination_unknown")
		respond(req, tx, 404, "Service Code Not Found")
	case s.dialOffice(req, tx, caller, number):
		return
	case len(routes.trunks) > 0:
		s.outgoingTrunkCall(req, tx, routes, caller, number)
	default:
		traceOutboundRoute(tx, outboundDestination{})
		respond(req, tx, 404, "Not Found")
	}
}

func secureSDP(body []byte) bool {
	return bytes.Contains(body, []byte("a=crypto:")) || bytes.Contains(body, []byte("RTP/SAVP"))
}

func validOffer(req *sip.Request, tx sip.ServerTransaction) bool {
	if require := req.GetHeader("Require"); require != nil {
		respond(req, tx, 420, "Bad Extension", sip.NewHeader("Unsupported", require.Value()))
		return false
	}
	if !securePhone(req.Transport()) && secureSDP(req.Body()) {
		traceProblem(tx, "secure_audio_requires_tls")
		respond(req, tx, 488, "Secure Audio Requires TLS")
		return false
	}
	if req.Contact() == nil || !req.From().Params.Has("tag") || !hasAudioSDP(req.ContentType(), req.Body()) {
		traceProblem(tx, "invalid_offer")
		respond(req, tx, 488, "Audio SDP Offer Required")
		return false
	}
	return true
}

func (s *Server) callExtension(req *sip.Request, tx sip.ServerTransaction, caller *storage.SIPExtension, number string) {
	callee := s.resolveExtension(req, tx, routingScope{tenantID: caller.TenantID}, number)
	if callee == nil {
		return
	}
	record := storage.SIPCall{TenantID: caller.TenantID, CallerID: caller.UserID, CalleeID: callee.UserID,
		CallerExtension: caller.Number, CalleeExtension: callee.Number}
	s.placeCall(req, tx, record, s.localIdentity(caller.Number), s.phonePeer(callee))
}

func (s *Server) resolveExtension(req *sip.Request, tx sip.ServerTransaction, scope routingScope, number string) *storage.SIPExtension {
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	callee, err := s.findExtension(ctx, scope.tenantID, number)
	if err == nil && scope.domainID != "" && callee.DomainID != scope.domainID {
		err = storage.ErrNotFound
	}
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			traceProblem(tx, "destination_unknown")
			respond(req, tx, 404, "Not Found")
		} else {
			respond(req, tx, 503, "Service Unavailable")
		}
		return nil
	}
	target, err := s.followForwarding(ctx, callee)
	if err != nil {
		if errors.Is(err, storage.ErrSIPForwardLoop) {
			traceProblem(tx, "forward_loop")
			respond(req, tx, 483, "Too Many Hops")
		} else {
			respond(req, tx, 503, "Service Unavailable")
		}
		return nil
	}
	if target.UserID != callee.UserID {
		traceRoute(tx, "call_forward", target.Number, "")
	}
	return target
}

func (s *Server) phonePeer(callee *storage.SIPExtension) callPeer {
	if callee.DoNotDisturb {
		return callPeer{dnd: true, line: callee}
	}
	if p := s.webDestination(callee); p != nil {
		uri, err := sourceURI(callee.Number, p.source)
		if err == nil {
			return callPeer{uri: uri, identity: s.localIdentity(callee.Number), source: p.source, webKey: p.key, line: callee}
		}
	}
	reg, ok := s.lookupRegistration(callee.CredentialID)
	if !ok {
		return callPeer{line: callee}
	}
	uri, err := flowURI(reg.contact.User, reg.source, reg.transport)
	if err != nil {
		return callPeer{line: callee}
	}
	return callPeer{uri: uri, identity: s.localIdentity(callee.Number), source: reg.source, transport: reg.transport, line: callee}
}

func (s *Server) localIdentity(number string) sip.Uri {
	return sip.Uri{User: number, Host: s.addr.Addr().String(), Port: int(s.addr.Port())}
}

func (s *Server) placeCall(req *sip.Request, tx sip.ServerTransaction, record storage.SIPCall, identity sip.Uri, to callPeer) {
	to.voice = s.routing.active.Load().voice[record.TenantID]
	record.ID, record.StartedAt, record.Status = storage.NewID(), time.Now().Unix(), 500
	defer func() {
		record.EndedAt = time.Now().Unix()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.store.SaveSIPCall(ctx, record); err != nil {
			s.log.Warn("cannot record SIP call", "error", err)
		}
	}()
	releaseCaller := func() {}
	if record.CallerID != "" {
		if !s.reserveFor(record.CallerID, "", req.Recipient.User) {
			traceProblem(tx, "line_busy")
			record.Status = 486
			respond(req, tx, 486, "Busy Here")
			return
		}
		releaseCaller = sync.OnceFunc(func() { s.releaseUser(record.CallerID) })
		defer releaseCaller()
	}

	callerURI, err := flowURI(req.Contact().Address.User, req.Source(), req.Transport())
	if err != nil {
		record.Status = 400
		respond(req, tx, 400, "Bad Source Address")
		return
	}
	ua := s.phoneDialogs(req.Transport())
	if to.trunk != nil && !to.carrier {
		ua = &to.trunk.dialogs
	}
	inReq := req.Clone()
	for inReq.RemoveHeader("Record-Route") {
	}
	inReq.Contact().Address = callerURI
	in, err := ua.ReadInvite(dialogInvite(inReq), tx)
	if err != nil {
		record.Status = 400
		respond(req, tx, 400, "Invalid INVITE")
		return
	}
	defer in.Close()
	if err := in.Respond(100, "Trying", nil); err != nil {
		return
	}

	var alternatives []callPeer
	if to.carrier {
		alternatives = to.trunk.destinations(in.Context(), record.CalleeExtension)
		if len(alternatives) == 0 {
			record.Status = 503
			traceProblem(tx, "destination_send_failure")
			_ = in.Respond(503, "No Trunk Available", nil)
			return
		}
	}
	visited := make(map[string]bool)
	for in.Context().Err() == nil && s.ctx.Err() == nil {
		if len(alternatives) > 0 {
			next := alternatives[0]
			alternatives = alternatives[1:]
			next.hasBackup = len(alternatives) > 0
			next.voice = to.voice
			to = next
			identity = to.trunk.remoteURI(to.trunk.callerID)
			record.Trunk = to.trunk.name
			if diagnostic, ok := tx.(*diagnosticTransaction); ok {
				diagnostic.owner.mu.Lock()
				diagnostic.call.Trunk = record.Trunk
				diagnostic.owner.mu.Unlock()
			}
		}
		if to.line != nil {
			record.CalleeID, record.CalleeExtension = to.line.UserID, to.line.Number
			visited[to.line.UserID] = true
		}
		failure := s.offerCall(req, tx, &record, identity, to, in, callerURI)
		if failure.code == 0 {
			return
		}
		if in.Context().Err() != nil {
			break
		}
		if failure.tryBackup && len(alternatives) > 0 {
			continue
		}
		if target := s.conditionalDestination(in.Context(), tx, to.line, failure.condition, visited); target != nil {
			next := s.phonePeer(target)
			next.trunk, next.voice = to.trunk, to.voice
			to = next
			continue
		}

		record.Status = failure.code
		if (failure.code == 480 || failure.code == 486 || failure.code == 603) &&
			to.canVoicemail(&record) && record.CallerID != record.CalleeID &&
			s.voicemail(req, tx, &record, to.trunk, in, nil) {
			return
		}
		// Once the call has no remaining route, its line can immediately
		// accept a new INVITE while the previous transaction waits for ACK.
		releaseCaller()
		_ = in.Respond(failure.code, failure.reason, nil)
		return
	}
	if errors.Is(context.Cause(in.Context()), sip.ErrTransactionCanceled) {
		record.Status = 487
	}
}

type callFailure struct {
	tryBackup bool
	code      int
	reason    string
	condition storage.SIPForwardCondition
}

func (s *Server) offerCall(req *sip.Request, tx sip.ServerTransaction, record *storage.SIPCall, identity sip.Uri, to callPeer, in *sipgo.DialogServerSession, callerURI sip.Uri) callFailure {
	if to.dnd {
		traceProblem(tx, "do_not_disturb")
		return callFailure{code: 486, reason: "Busy Here", condition: storage.SIPForwardBusy}
	}
	if to.source == "" {
		traceProblem(tx, "destination_unregistered")
		return callFailure{code: 480, reason: "Temporarily Unavailable", condition: storage.SIPForwardNoAnswer}
	}
	releasePeer := func() {}
	if record.CalleeID != "" {
		reserved, waiting := s.reserveIncoming(record.CallerID, to.line, true)
		if !reserved {
			traceProblem(tx, "line_busy")
			return callFailure{code: 486, reason: "Busy Here", condition: storage.SIPForwardBusy}
		}
		calleeID := record.CalleeID
		releasePeer = sync.OnceFunc(func() { s.releaseUser(calleeID) })
		defer releasePeer()
		to.waiting = waiting
	}
	return s.connectPeer(req, tx, record, identity, to, in, callerURI, releasePeer)
}

func (to callPeer) canVoicemail(record *storage.SIPCall) bool {
	return to.voice != nil && to.voice.voicemail && record.CalleeID != ""
}

func (s *Server) reserveIncoming(caller string, line *storage.SIPExtension, allowWaiting bool) (reserved, waiting bool) {
	if line == nil || caller == line.UserID {
		return false, false
	}
	if !allowWaiting || !line.CallWaiting {
		return s.reserve("", line.UserID), false
	}

	// Keep admission and the count of established conversations consistent.
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	busy := s.busy[line.UserID]
	if busy >= 2 || (busy == 1 && s.talking[line.UserID] == 0) {
		return false, false
	}
	s.busy[line.UserID]++
	return true, busy == 1
}

func (s *Server) reserve(caller, callee string) bool {
	return s.reserveFor(caller, callee, "")
}

func (s *Server) reserveFor(caller, callee, number string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if caller == callee || s.busy[callee] > 0 {
		return false
	}
	ticket, ok := s.transfers[caller]
	transfer := ok && ticket.target == number && time.Now().Before(ticket.expiry)
	if s.busy[caller] > 0 && !transfer {
		return false
	}
	if transfer {
		delete(s.transfers, caller)
	}
	for _, id := range []string{caller, callee} {
		if id != "" {
			s.busy[id]++
		}
	}
	return true
}

func (s *Server) connectPeer(req *sip.Request, tx sip.ServerTransaction, record *storage.SIPCall, identity sip.Uri, to callPeer, in *sipgo.DialogServerSession, callerURI sip.Uri, releasePeer func()) callFailure {
	outUA := s.phoneDialogs(to.transport)
	var err error
	secureIn, secureOut := securePhone(req.Transport()), securePhone(to.transport)
	auth := sipgo.DigestAuth{}
	offer := req.Body()
	var relay *mediaRelay
	if t := to.trunk; t != nil {
		from, _ := netip.ParseAddrPort(req.Source())
		dest, _ := netip.ParseAddrPort(to.source)
		advertise := [2]netip.Addr{s.addr.Addr(), s.addr.Addr()}
		peers := [2]mediaPeer{{ip: from.Addr()}, {ip: dest.Addr()}}
		provider := 0
		if to.carrier {
			provider, outUA, auth = 1, &t.dialogs, t.credentials
		}
		advertise[provider], peers[provider].networks = t.mediaIP, t.mediaNets
		relay, err = t.ports.relay(advertise, peers)
		if err != nil {
			traceProblem(tx, "media_resources")
			return callFailure{code: 503, reason: "Media Resources Unavailable"}
		}
		defer relay.close()
		traceMedia(tx, relay)
		relay.ends[0].setSecure(secureIn)
		relay.ends[1].setSecure(secureOut)
		offer, err = relay.rewrite(0, offer)
		if err != nil {
			traceProblem(tx, "invalid_offer")
			return callFailure{code: 488, reason: "Unsupported Media Offer"}
		}
	}
	if relay == nil && (secureIn || secureOut || to.voice != nil && to.voice.recording || to.canVoicemail(record)) {
		relay, err = s.voiceRelay(req, nil, to.source)
		if err != nil {
			traceProblem(tx, "media_resources")
			return callFailure{code: 503, reason: "Media Resources Unavailable"}
		}
		defer relay.close()
		traceMedia(tx, relay)
		relay.ends[0].setSecure(secureIn)
		relay.ends[1].setSecure(secureOut)
		offer, err = relay.rewrite(0, offer)
		if err != nil {
			traceProblem(tx, "invalid_offer")
			return callFailure{code: 488, reason: "Unsupported Media Offer"}
		}
	}
	outReq := sip.NewRequest(sip.INVITE, to.uri)
	from := &sip.FromHeader{Address: identity, Params: sip.NewParams()}
	if !to.carrier {
		from.DisplayName = s.phoneName(record.TenantID, record.CalleeID, record.CallerID, record.CallerExtension)
	}
	outReq.AppendHeader(from)
	outReq.AppendHeader(&sip.ToHeader{Address: to.identity})
	outReq.From().Params.Add("tag", storage.NewID())
	outReq.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	to.addWebHeaders(outReq)
	videoCaller, videoCallee := s.videoCallPeers(req, record, to)
	if videoCaller != nil {
		outReq.AppendHeader(videoCaller)
	}
	outReq.SetBody(offer)
	outReq.SetTransport(dialogTransport(to.transport))
	outReq.SetDestination(to.source)
	ringTimeout := 45 * time.Second
	if to.line != nil && to.line.ForwardNoAnswerUserID != "" {
		ringTimeout = conditionalRingTimeout
	}
	setup, cancelSetup := context.WithTimeout(in.Context(), ringTimeout)
	defer cancelSetup()
	stopOnShutdown := context.AfterFunc(s.ctx, cancelSetup)
	defer stopOnShutdown()
	out, err := outUA.WriteInvite(setup, outReq)
	if err != nil {
		traceProblem(tx, "destination_send_failure")
		return callFailure{tryBackup: to.hasBackup, code: 503, reason: "Service Unavailable", condition: storage.SIPForwardNoAnswer}
	}
	defer out.Close()
	tracePeerCallID(tx, out.InviteRequest.CallID())
	var ringing *ringingPickup
	progress := false
	err = waitOutbound(setup, out, sipgo.AnswerOptions{Username: auth.Username, Password: auth.Password, OnResponse: func(res *sip.Response) error {
		if res.Source() != to.source {
			return errors.New("unexpected SIP response source")
		}
		if !res.IsProvisional() {
			s.endRingingPickup(ringing)
		}
		if res.StatusCode == sip.StatusRinging && ringing == nil && to.line != nil && s.addr.Addr().Is4() {
			if formats := pickupFormats(req.Body()); len(formats) > 0 {
				ringing = &ringingPickup{tenantID: record.TenantID, callerID: record.CallerID, calleeID: record.CalleeID,
					formats: formats, ctx: setup, cancel: cancelSetup, request: req, relay: relay}
				s.markRingingPickup(ringing)
			}
		}
		tracePeerResponse(tx, res.StatusCode)
		if res.StatusCode == 180 || res.StatusCode == 183 {
			progress = true
			if hasAudioSDP(res.ContentType(), res.Body()) && (secureOut || !secureSDP(res.Body())) {
				if to.canVoicemail(record) || (to.line != nil && (to.line.ForwardBusyUserID != "" || to.line.ForwardNoAnswerUserID != "")) {
					return in.Respond(180, "Ringing", nil)
				}
				body := res.Body()
				if relay != nil {
					var err error
					body, err = relay.rewrite(1, body)
					if err != nil {
						return in.Respond(180, "Ringing", nil)
					}
				}
				return in.Respond(res.StatusCode, res.Reason, body, sip.NewHeader("Content-Type", "application/sdp"))
			}
			return in.Respond(res.StatusCode, res.Reason, nil)
		}
		return nil
	}}, to.hasBackup)
	picker := s.endRingingPickup(ringing)
	if picker != nil || err != nil {
		s.closeCanceledPeer(out, to)
	}
	if picker != nil {
		releasePeer()
		s.connectPickup(in.Context(), tx, in, record, to.voice, picker)
		return callFailure{}
	}
	if err != nil {
		if errors.Is(context.Cause(in.Context()), sip.ErrTransactionCanceled) {
			record.Status = 487
			return callFailure{}
		}
		if errors.Is(setup.Err(), context.DeadlineExceeded) {
			traceProblem(tx, "destination_timeout")
			return callFailure{code: 480, reason: "Temporarily Unavailable", condition: storage.SIPForwardNoAnswer}
		}
		failure := failedSIPOffer(err)
		failure.tryBackup = to.hasBackup && !progress && trunkUnavailable(err)
		return failure
	}

	res := peerAnswer(out.InviteResponse, to)
	out.InviteResponse = res
	bridge := &bridge{ended: make(chan bool, 1)}
	first := callLeg{source: req.Source(), transport: req.Transport(), bridge: bridge, incoming: in, tenantID: record.TenantID}
	second := callLeg{source: to.source, transport: legTransport(to.transport), bridge: bridge, outgoing: out, tenantID: record.TenantID}
	if record.Direction == "" {
		first.transferUser, second.transferUser = record.CalleeID, record.CallerID
		first.forward = dialogForward(res.Contact().Address, out.Do)
		second.forward = dialogForward(callerURI, in.Do)
	}
	s.mu.Lock()
	s.legs[in.ID], s.legs[out.ID] = first, second
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.legs, in.ID)
		delete(s.legs, out.ID)
		s.mu.Unlock()
	}()

	if err := out.Ack(s.ctx); err != nil {
		record.Status = 502
		_ = in.Respond(502, "Bad Gateway", nil)
		return callFailure{}
	}
	answer := res.Body()
	validAnswer := hasAudioSDP(res.ContentType(), answer) && (secureOut || !secureSDP(answer))
	if validAnswer && relay != nil {
		answer, err = relay.rewrite(1, answer)
		validAnswer = err == nil
	}
	if !validAnswer {
		traceProblem(tx, "invalid_answer")
		record.Status = 488
		s.endLeg(out.Bye)
		_ = in.Respond(488, "Audio SDP Answer Required", nil)
		return callFailure{}
	}
	response := sip.NewSDPResponseFromRequest(in.InviteRequest, answer)
	if videoCallee != nil {
		response.AppendHeader(videoCallee)
	}
	if err := in.WriteResponse(response); err != nil {
		// ACK and a rapid BYE may be processed before the response waiter
		// resumes. Account for the 200 actually sent to the originating leg.
		if answeredAt := traceAnswerTime(tx); !answeredAt.IsZero() {
			record.Status, record.AnsweredAt = 200, answeredAt.Unix()
		} else if errors.Is(context.Cause(in.Context()), sip.ErrTransactionCanceled) {
			record.Status = 487
		}
		s.endLeg(out.Bye)
		return callFailure{}
	}
	record.Status, record.AnsweredAt = 200, time.Now().Unix()
	if to.voice != nil && to.voice.recording && relay != nil {
		defer s.recordConversation(record, relay)()
	}
	timer := time.NewTimer(maxCallTime)
	defer timer.Stop()
	revoked, untrack := s.trackCall(record)
	defer untrack()
	finishConversation := s.startConversation(record, nil)
	select {
	case incoming := <-bridge.ended:
		finishConversation()
		if incoming {
			s.endLeg(out.Bye)
		} else {
			s.endLeg(in.Bye)
		}
	case <-revoked:
		finishConversation()
		s.endLeg(out.Bye)
		s.endLeg(in.Bye)
	case <-timer.C:
		finishConversation()
		s.endLeg(out.Bye)
		s.endLeg(in.Bye)
	case <-s.ctx.Done():
		finishConversation()
	}
	return callFailure{}
}

// Only direct internal calls within one domain can move into a private
// Tayga meeting. Never copy caller-provided identity headers.
func (s *Server) videoCallPeers(req *sip.Request, record *storage.SIPCall, to callPeer) (caller, callee sip.Header) {
	if record.Direction != "" || record.CallerID == "" || to.line == nil ||
		(to.webKey == "" && req.GetHeader(webSIPHeader) == nil) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()
	line, err := s.store.GetSIPExtension(ctx, record.CallerID)
	if err != nil || line.TenantID != to.line.TenantID || line.DomainID == "" || line.DomainID != to.line.DomainID {
		return nil, nil
	}
	header := func(peerID string) sip.Header {
		return sip.NewHeader(webVideoPeerHeader, record.ID+";"+peerID)
	}
	if to.webKey != "" {
		caller = header(record.CallerID)
	}
	if p := s.webDestination(line); p != nil && p.source == req.Source() {
		callee = header(to.line.UserID)
	}
	return caller, callee
}

// A successful final response can cross CANCEL. Close that dialog explicitly.
func (s *Server) closeCanceledPeer(out *sipgo.DialogClientSession, peer callPeer) {
	if res := out.InviteResponse; res != nil && res.IsSuccess() && res.Source() == peer.source {
		out.InviteResponse = peerAnswer(res, peer)
		if out.Ack(s.ctx) == nil {
			s.endLeg(out.Bye)
		}
	}
}

func peerAnswer(answer *sip.Response, to callPeer) *sip.Response {
	res := answer.Clone()
	for res.RemoveHeader("Record-Route") {
	}
	if contact := res.Contact(); contact != nil {
		contact.Address, _ = flowURI(contact.Address.User, to.source, to.transport)
	} else {
		address, _ := flowURI(to.uri.User, to.source, to.transport)
		res.AppendHeader(&sip.ContactHeader{Address: address})
	}
	return res
}

func failedSIPOffer(err error) callFailure {
	var rejection *sipgo.ErrDialogResponse
	if errors.As(err, &rejection) {
		switch rejection.Res.StatusCode {
		case 404, 484:
			return callFailure{code: 404, reason: "Not Found"}
		case 486, 600:
			return callFailure{code: 486, reason: "Busy Here", condition: storage.SIPForwardBusy}
		case 408, 480:
			return callFailure{code: 480, reason: "Temporarily Unavailable", condition: storage.SIPForwardNoAnswer}
		case 488, 415:
			return callFailure{code: 488, reason: "Not Acceptable Here"}
		case 603:
			return callFailure{code: 603, reason: "Decline"}
		}
	}
	return callFailure{code: 480, reason: "Temporarily Unavailable"}
}

func (s *Server) findLeg(req *sip.Request) callLeg {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := sip.DialogIDFromRequestUAS(req)
	if leg, ok := s.legs[id]; err == nil && ok && leg.incoming != nil && leg.source == req.Source() && leg.transport == req.Transport() {
		return leg
	}
	id, err = sip.DialogIDFromRequestUAC(req)
	if leg, ok := s.legs[id]; err == nil && ok && leg.outgoing != nil && leg.source == req.Source() && leg.transport == req.Transport() {
		return leg
	}
	return callLeg{}
}

func (s *Server) ack(req *sip.Request, tx sip.ServerTransaction) {
	if leg := s.findLeg(req); leg.incoming != nil {
		_ = leg.incoming.ReadAck(req, tx)
	}
}

func (s *Server) bye(req *sip.Request, tx sip.ServerTransaction) {
	leg := s.findLeg(req)
	if leg.bridge == nil {
		respond(req, tx, 481, "Call Does Not Exist")
		return
	}
	if leg.incoming != nil {
		if err := leg.incoming.ReadBye(req, tx); err != nil {
			respond(req, tx, 400, "Invalid BYE")
			return
		}
	} else if err := leg.outgoing.ReadBye(req, tx); err != nil {
		respond(req, tx, 400, "Invalid BYE")
		return
	}
	leg.bridge.once.Do(func() { leg.bridge.ended <- leg.incoming != nil })
}

func (s *Server) endLeg(bye func(context.Context) error) {
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	_ = bye(ctx)
}

func hasAudioSDP(contentType *sip.ContentTypeHeader, body []byte) bool {
	return contentType != nil && strings.EqualFold(contentType.Value(), "application/sdp") && bytes.Contains(body, []byte("\nm=audio "))
}
