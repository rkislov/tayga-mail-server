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
	dnd       bool
	trunk     *trunk
	webKey    string
	voice     *tenantVoice
}

func (s *Server) invite(req *sip.Request, tx sip.ServerTransaction) {
	if req.To().Params.Has("tag") {
		respond(req, tx, 488, "Media Renegotiation Unsupported")
		return
	}
	routes := s.routing.active.Load()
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
	if caller, web := s.webCaller(req); web {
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
		traceRoute(tx, "extension", number, "")
		s.callExtension(req, tx, caller, number)
	case strings.HasPrefix(number, "*"):
		traceProblem(tx, "destination_unknown")
		respond(req, tx, 404, "Service Code Not Found")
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
	if req.Transport() != "TLS" && secureSDP(req.Body()) {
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
		return callPeer{dnd: true}
	}
	if p := s.webDestination(callee); p != nil {
		uri, err := sourceURI(callee.Number, p.source)
		if err == nil {
			return callPeer{uri: uri, identity: s.localIdentity(callee.Number), source: p.source, webKey: p.key}
		}
	}
	reg, ok := s.lookupRegistration(callee.CredentialID)
	if !ok {
		return callPeer{}
	}
	uri, err := flowURI(reg.contact.User, reg.source, reg.transport)
	if err != nil {
		return callPeer{}
	}
	return callPeer{uri: uri, identity: s.localIdentity(callee.Number), source: reg.source, transport: reg.transport}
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
	if to.source == "" {
		code, reason, problem := 480, "Temporarily Unavailable", "destination_unregistered"
		if to.dnd {
			code, reason, problem = 486, "Busy Here", "do_not_disturb"
		}
		traceProblem(tx, problem)
		if to.canVoicemail(&record) && record.CallerID != record.CalleeID && s.unreachableVoicemail(req, tx, &record, to.trunk) {
			return
		}
		record.Status = code
		respond(req, tx, code, reason)
		return
	}
	if !s.reserveFor(record.CallerID, record.CalleeID, req.Recipient.User) {
		traceProblem(tx, "line_busy")
		if to.canVoicemail(&record) && record.CallerID != record.CalleeID && s.unreachableVoicemail(req, tx, &record, to.trunk) {
			return
		}
		record.Status = 486
		respond(req, tx, 486, "Busy Here")
		return
	}
	defer s.releaseUser(record.CallerID)
	defer s.releaseUser(record.CalleeID)
	s.connect(req, tx, &record, identity, to)
}

func (to callPeer) canVoicemail(record *storage.SIPCall) bool {
	return to.voice != nil && to.voice.voicemail && record.CalleeID != ""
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

func (s *Server) connect(req *sip.Request, tx sip.ServerTransaction, record *storage.SIPCall, identity sip.Uri, to callPeer) {
	callerURI, err := flowURI(req.Contact().Address.User, req.Source(), req.Transport())
	if err != nil {
		respond(req, tx, 400, "Bad Source Address")
		return
	}
	inUA, outUA := s.phoneDialogs(req.Transport()), s.phoneDialogs(to.transport)
	secureIn, secureOut := req.Transport() == "TLS", to.transport == "TLS"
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
		} else {
			inUA = &t.dialogs
		}
		advertise[provider], peers[provider].networks = t.mediaIP, t.mediaNets
		relay, err = t.ports.relay(advertise, peers)
		if err != nil {
			traceProblem(tx, "media_resources")
			record.Status = 503
			respond(req, tx, 503, "Media Resources Unavailable")
			return
		}
		defer relay.close()
		traceMedia(tx, relay)
		relay.ends[0].setSecure(secureIn)
		relay.ends[1].setSecure(secureOut)
		offer, err = relay.rewrite(0, offer)
		if err != nil {
			traceProblem(tx, "invalid_offer")
			record.Status = 488
			respond(req, tx, 488, "Unsupported Media Offer")
			return
		}
	}
	if relay == nil && (secureIn || secureOut || to.voice != nil && to.voice.recording || to.canVoicemail(record)) {
		relay, err = s.voiceRelay(req, nil, to.source)
		if err != nil {
			traceProblem(tx, "media_resources")
			record.Status = 503
			respond(req, tx, 503, "Media Resources Unavailable")
			return
		}
		defer relay.close()
		traceMedia(tx, relay)
		relay.ends[0].setSecure(secureIn)
		relay.ends[1].setSecure(secureOut)
		offer, err = relay.rewrite(0, offer)
		if err != nil {
			traceProblem(tx, "invalid_offer")
			record.Status = 488
			respond(req, tx, 488, "Unsupported Media Offer")
			return
		}
	}
	inReq := req.Clone()
	for inReq.RemoveHeader("Record-Route") {
	}
	inReq.Contact().Address = callerURI
	in, err := inUA.ReadInvite(inReq, tx)
	if err != nil {
		respond(req, tx, 400, "Invalid INVITE")
		return
	}
	defer in.Close()
	if err := in.Respond(100, "Trying", nil); err != nil {
		return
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
	if to.webKey != "" {
		outReq.AppendHeader(sip.NewHeader(webSIPHeader, to.webKey))
	}
	outReq.SetBody(offer)
	if secureOut {
		outReq.SetTransport("TLS")
	} else {
		outReq.SetTransport("UDP")
	}
	outReq.SetDestination(to.source)
	setup, cancelSetup := context.WithTimeout(in.Context(), 45*time.Second)
	defer cancelSetup()
	stopOnShutdown := context.AfterFunc(s.ctx, cancelSetup)
	defer stopOnShutdown()
	out, err := outUA.WriteInvite(setup, outReq)
	if err != nil {
		traceProblem(tx, "destination_send_failure")
		record.Status = 503
		_ = in.Respond(503, "Service Unavailable", nil)
		return
	}
	defer out.Close()
	tracePeerCallID(tx, out.InviteRequest.CallID())
	err = out.WaitAnswer(setup, sipgo.AnswerOptions{Username: auth.Username, Password: auth.Password, OnResponse: func(res *sip.Response) error {
		if res.Source() != to.source {
			return errors.New("unexpected SIP response source")
		}
		tracePeerResponse(tx, res.StatusCode)
		if res.StatusCode == 180 || res.StatusCode == 183 {
			if hasAudioSDP(res.ContentType(), res.Body()) && (secureOut || !secureSDP(res.Body())) {
				if to.canVoicemail(record) {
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
	}})
	if err != nil {
		if errors.Is(context.Cause(in.Context()), sip.ErrTransactionCanceled) {
			record.Status = 487 // sipgo's server transaction already sent the final response.
			return
		}
		code, reason := 480, "Temporarily Unavailable"
		var rejection *sipgo.ErrDialogResponse
		if errors.As(err, &rejection) {
			switch rejection.Res.StatusCode {
			case 404, 484:
				code, reason = 404, "Not Found"
			case 486, 600:
				code, reason = 486, "Busy Here"
			case 488, 415:
				code, reason = 488, "Not Acceptable Here"
			case 603:
				code, reason = 603, "Decline"
			}
		} else if errors.Is(err, context.DeadlineExceeded) || errors.Is(setup.Err(), context.DeadlineExceeded) {
			traceProblem(tx, "destination_timeout")
		}
		record.Status = code
		if (code == 480 || code == 486 || code == 603) && to.canVoicemail(record) && s.voicemail(req, tx, record, to.trunk, in, relay) {
			return
		}
		_ = in.Respond(code, reason, nil)
		return
	}

	// Each leg has its own dialog. Keep subsequent signaling on the authenticated
	// device's observed address and pass only its SDP to the other device.
	res := out.InviteResponse.Clone()
	for res.RemoveHeader("Record-Route") {
	}
	if contact := res.Contact(); contact != nil {
		contact.Address, _ = flowURI(contact.Address.User, to.source, to.transport)
	} else {
		address, _ := flowURI(to.uri.User, to.source, to.transport)
		res.AppendHeader(&sip.ContactHeader{Address: address})
	}
	out.InviteResponse = res
	bridge := &bridge{ended: make(chan bool, 1)}
	first := callLeg{source: req.Source(), transport: req.Transport(), bridge: bridge, incoming: in, tenantID: record.TenantID}
	second := callLeg{source: to.source, transport: outReq.Transport(), bridge: bridge, outgoing: out, tenantID: record.TenantID}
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
		return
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
		return
	}
	if err := in.RespondSDP(answer); err != nil {
		if errors.Is(context.Cause(in.Context()), sip.ErrTransactionCanceled) {
			record.Status = 487
		}
		s.endLeg(out.Bye)
		return
	}
	record.Status, record.AnsweredAt = 200, time.Now().Unix()
	if to.voice != nil && to.voice.recording && relay != nil {
		defer s.recordConversation(record, relay)()
	}
	timer := time.NewTimer(maxCallTime)
	defer timer.Stop()
	finishConversation := s.startConversation(record, nil)
	select {
	case incoming := <-bridge.ended:
		finishConversation()
		if incoming {
			s.endLeg(out.Bye)
		} else {
			s.endLeg(in.Bye)
		}
	case <-timer.C:
		finishConversation()
		s.endLeg(out.Bye)
		s.endLeg(in.Bye)
	case <-s.ctx.Done():
		finishConversation()
	}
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
