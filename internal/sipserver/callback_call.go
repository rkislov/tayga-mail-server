package sipserver

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) tryQueueCallback(job *queueCallback) *queueCallbackResult {
	waiting := func(status, reason string) *queueCallbackResult {
		return &queueCallbackResult{from: storage.SIPCallbackWaiting, status: status, reason: reason}
	}
	if time.Now().UnixMilli() >= job.ExpiresMS {
		return waiting(storage.SIPCallbackExpired, "wait_timeout")
	}
	ctx, cancel := context.WithDeadline(s.ctx, time.UnixMilli(job.ExpiresMS))
	defer cancel()
	routes := s.routing.active.Load()
	voice := routes.voice[job.TenantID]
	if voice == nil || voice.queues[job.Extension] == nil || voice.queues[job.Extension].Callback == nil {
		return waiting(storage.SIPCallbackFailed, "queue_changed")
	}
	queue := voice.queues[job.Extension]
	destination, err := s.callbackPeer(ctx, job, routes, queue)
	if errors.Is(err, storage.ErrNotFound) || errors.Is(err, errCallbackOffline) && time.Now().After(job.recoveryUntil) {
		return waiting(storage.SIPCallbackFailed, "destination_unavailable")
	}
	if err != nil {
		return nil
	}
	for _, extension := range s.queueOrder(job.TenantID, queue) {
		if ctx.Err() != nil {
			return nil
		}
		if result := s.offerQueueCallback(ctx, job, voice, queue, extension, destination); result != nil {
			return result
		}
	}
	return nil
}

func (s *Server) callbackPeer(ctx context.Context, job *queueCallback, routes *routingSnapshot, queue *VoiceQueue) (callPeer, error) {
	if job.UserID != "" {
		user, err := s.findExtension(ctx, job.TenantID, job.Number)
		if err != nil {
			return callPeer{}, err
		}
		if user.UserID != job.UserID {
			return callPeer{}, storage.ErrNotFound
		}
		peer := s.phonePeer(user)
		if peer.source == "" {
			return callPeer{}, errCallbackOffline
		}
		return peer, nil
	}
	if allowedCallbackNumber(queue.Callback, job.Number) {
		for _, t := range routes.trunks {
			if t.tenantID == job.TenantID && t.domainID == "" && t.name == queue.Callback.Trunk && t.callerID != "" {
				uri := t.remoteURI(job.Number)
				return callPeer{uri: uri, identity: uri, source: t.peer.String(), carrier: true, trunk: t}, nil
			}
		}
	}
	return callPeer{}, storage.ErrNotFound
}

func (s *Server) offerQueueCallback(ctx context.Context, job *queueCallback, voice *tenantVoice, queue *VoiceQueue, extension string, destination callPeer) *queueCallbackResult {
	agent, err := s.findExtension(ctx, job.TenantID, extension)
	if err != nil || agent.UserID == job.UserID || !s.reserve("", agent.UserID) {
		return nil
	}
	var releaseWithResult bool
	defer func() {
		if !releaseWithResult {
			s.releaseUser(agent.UserID)
		}
	}()
	peer := s.phonePeer(agent)
	if peer.source == "" {
		return nil
	}
	key := queueOfferKey{job.key(), agent.UserID}
	offer := s.beginQueueOffer(ctx, key, agent)
	if offer == nil {
		return nil
	}
	defer s.finishQueueOffer(key, offer)
	relay, err := s.callbackRelay(peer, destination)
	if err != nil {
		return nil
	}
	defer relay.close()

	setup, stop := context.WithTimeoutCause(offer.ctx, 12*time.Second, errQueueOfferTimeout)
	bridge := &bridge{ended: make(chan bool, 1)}
	name := s.phoneName(job.TenantID, agent.UserID, job.UserID, job.Number)
	operator, codec, ringing, err := s.dialCallbackLeg(setup, bridge, relay, 0, peer, s.localIdentity(job.Number), name, "0 8")
	if missedQueueOffer(offer.ctx, setup, ringing, err) {
		job.agents[agent.UserID] = storage.SIPQueueCallAgent{Extension: agent.Number}
	}
	stop()
	if err != nil {
		return nil
	}
	defer operator.close(s)
	if !s.finishQueueOffer(key, offer) || ctx.Err() != nil || operator.Context().Err() != nil {
		return nil
	}
	if job.UserID != "" {
		if !s.reserve("", job.UserID) {
			return nil
		}
		defer s.releaseUser(job.UserID)
	}
	// Recheck the target after offering to the agent. A deleted route or a replaced
	// device cannot be used to originate a new call.
	routes := s.routing.active.Load()
	current := routes.voice[job.TenantID]
	if current == nil || current.queues[job.Extension] == nil || current.queues[job.Extension].Callback == nil {
		return nil
	}
	pinned, err := s.callbackPeer(ctx, job, routes, current.queues[job.Extension])
	if err != nil || !sameCallbackPeer(destination, pinned) {
		return nil
	}
	claimed, err := s.store.BeginSIPQueueCallback(ctx, job.TenantID, job.ID, time.Now().UnixMilli())
	if err != nil || !claimed {
		return nil
	}
	record := storage.SIPCall{
		ID: job.ID, TenantID: job.TenantID, CallerID: agent.UserID, CalleeID: job.UserID,
		CallerExtension: agent.Number, CalleeExtension: job.Number, StartedAt: time.Now().Unix(), Status: 480,
	}
	identity := s.localIdentity(queue.Extension)
	if destination.trunk != nil {
		record.Direction, record.Trunk = "outbound", destination.trunk.name
		identity = destination.trunk.remoteURI(destination.trunk.callerID)
	}
	defer s.saveVoiceCall(&record)

	dialCtx, stopDial := context.WithTimeout(s.ctx, 20*time.Second)
	stopOnHangup := context.AfterFunc(operator.Context(), stopDial)
	var seed [4]byte
	rand.Read(seed[:])
	player := &voiceSession{relay: relay, payload: codec, ssrc: binary.LittleEndian.Uint32(seed[:])}
	stopMusic := player.queueHold(dialCtx, s.callbackHoldMusic(job.TenantID, agent.DomainID, job.Extension, routes), nil)
	customer, _, _, err := s.dialCallbackLeg(dialCtx, bridge, relay, 1, destination, identity, "", strconv.Itoa(int(codec)))
	stopDial()
	stopOnHangup()
	stopMusic()
	if err != nil {
		failure := &queueCallbackResult{from: storage.SIPCallbackDialing, status: storage.SIPCallbackFailed, reason: "no_answer"}
		var rejection *sipgo.ErrDialogResponse
		switch {
		case errors.As(err, &rejection):
			record.Status = rejection.Res.StatusCode
			failure.reason = "destination_rejected"
		case operator.Context().Err() != nil:
			failure.reason = "agent_hangup"
		case s.ctx.Err() != nil:
			failure.reason = "interrupted"
		case errors.Is(err, errCallbackAudio):
			record.Status = 488
			failure.reason = "media"
		}
		return failure
	}
	defer customer.close(s)
	if operator.Context().Err() != nil {
		return &queueCallbackResult{from: storage.SIPCallbackDialing, status: storage.SIPCallbackFailed, reason: "agent_hangup"}
	}
	answered := time.Now()
	record.Status, record.AnsweredAt = 200, answered.Unix()
	revoked, untrack := s.trackCall(&record)
	defer untrack()
	finish := s.startConversation(&record, queue)
	if voice.recording {
		defer s.recordConversation(&record, relay)()
	}
	timer := time.NewTimer(maxCallTime)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
	case <-revoked:
	case <-operator.Context().Done():
	case <-customer.Context().Done():
	case <-timer.C:
	}
	finish()
	job.agents[agent.UserID] = storage.SIPQueueCallAgent{Extension: agent.Number, Answered: true}
	result := &queueCallbackResult{
		from: storage.SIPCallbackDialing, status: storage.SIPCallbackCompleted,
		waitMS: answered.UnixMilli() - job.QueuedMS, talkMS: time.Since(answered).Milliseconds(),
		release: func() { s.releaseUser(agent.UserID) },
	}
	releaseWithResult = true
	if queue.WrapSeconds > 0 {
		result.wrap = &storage.SIPQueueWrapUp{
			UserID: agent.UserID, Caller: job.Number, UntilMS: time.Now().Add(time.Duration(queue.WrapSeconds) * time.Second).UnixMilli(),
		}
	}
	return result
}

func sameCallbackPeer(a, b callPeer) bool {
	if a.source != b.source || a.transport != b.transport || a.webKey != b.webKey || a.carrier != b.carrier {
		return false
	}
	return !a.carrier || a.trunk.observationKey() == b.trunk.observationKey() &&
		a.trunk.callerID == b.trunk.callerID && a.trunk.mediaIP == b.trunk.mediaIP &&
		a.trunk.ports.min == b.trunk.ports.min && a.trunk.ports.max == b.trunk.ports.max && slices.Equal(a.trunk.mediaNets, b.trunk.mediaNets)
}

func (s *Server) callbackRelay(agent, customer callPeer) (*mediaRelay, error) {
	portPool := &s.voicePorts
	advertise := [2]netip.Addr{s.addr.Addr(), s.addr.Addr()}
	var peers [2]mediaPeer
	for i, peer := range [2]callPeer{agent, customer} {
		address, err := netip.ParseAddrPort(peer.source)
		if err != nil {
			return nil, err
		}
		peers[i].ip = address.Addr()
	}
	if customer.trunk != nil {
		t := customer.trunk
		portPool, advertise[1], peers[1].networks = &t.ports, t.mediaIP, t.mediaNets
	}
	relay, err := portPool.relay(advertise, peers)
	if err != nil {
		return nil, err
	}
	relay.ends[0].setSecure(agent.transport == "TLS")
	relay.ends[1].setSecure(customer.transport == "TLS")
	return relay, nil
}

var (
	errCallbackAudio   = errors.New("incompatible callback media")
	errCallbackOffline = errors.New("callback endpoint is offline")
)

type callbackLeg struct {
	*sipgo.DialogClientSession
	detach func()
}

func (leg *callbackLeg) close(s *Server) {
	defer leg.detach()
	if leg.Context().Err() == nil {
		s.endLeg(leg.Bye)
	}
	leg.Close()
}

func (s *Server) dialCallbackLeg(ctx context.Context, bridge *bridge, relay *mediaRelay, side int, peer callPeer, from sip.Uri, name, formats string) (*callbackLeg, uint8, bool, error) {
	ua := s.phoneDialogs(peer.transport)
	auth := sipgo.DigestAuth{}
	if peer.trunk != nil {
		ua, auth = &peer.trunk.dialogs, peer.trunk.credentials
	}
	req := sip.NewRequest(sip.INVITE, peer.uri)
	identity := &sip.FromHeader{DisplayName: name, Address: from, Params: sip.NewParams()}
	identity.Params.Add("tag", storage.NewID())
	req.AppendHeader(identity)
	req.AppendHeader(&sip.ToHeader{Address: peer.identity})
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	if peer.webKey != "" {
		req.AppendHeader(sip.NewHeader(webSIPHeader, peer.webKey))
	}
	req.SetBody(relay.voiceSDP(side, formats, -1))
	req.SetDestination(peer.source)
	if peer.transport == "TLS" {
		req.SetTransport("TLS")
	}
	out, err := ua.WriteInvite(ctx, req)
	if err != nil {
		return nil, 0, false, err
	}
	ringing := false
	err = out.WaitAnswer(ctx, sipgo.AnswerOptions{Username: auth.Username, Password: auth.Password, OnResponse: func(response *sip.Response) error {
		if response.Source() != peer.source {
			return errors.New("unexpected callback response source")
		}
		ringing = ringing || response.StatusCode == sip.StatusRinging || response.StatusCode == sip.StatusSessionInProgress
		return nil
	}})
	res := out.InviteResponse
	if res == nil || !res.IsSuccess() || res.Source() != peer.source {
		out.Close()
		if err == nil {
			err = errors.New("invalid callback response")
		}
		return nil, 0, ringing, err
	}
	// Pin the Contact to the validated endpoint before sending ACK, including
	// when a final response crosses cancellation.
	pinned := res.Clone()
	for pinned.RemoveHeader("Record-Route") {
	}
	for pinned.RemoveHeader("Contact") {
	}
	pinned.AppendHeader(&sip.ContactHeader{Address: peer.uri})
	out.InviteResponse = pinned
	leg := &callbackLeg{out, s.attachCallbackLeg(out, peer, bridge)}
	// Either phone can send its first RTP packet the moment it sees ACK.
	// Install the validated destination before then, unless CANCEL won.
	var audio sipAudio
	var mediaErr error
	if err == nil && ctx.Err() == nil {
		audio, mediaErr = readSIPAudio(res.Body())
		if mediaErr == nil && (formats == "0 8" || formats == strconv.Itoa(int(audio.payload))) {
			_, mediaErr = relay.rewrite(side, res.Body())
		} else {
			mediaErr = errCallbackAudio
		}
	}
	// A 2xx still needs ACK followed by BYE on cancellation or bad SDP.
	if ackErr := out.Ack(s.ctx); ackErr != nil {
		leg.detach()
		out.Close()
		return nil, 0, ringing, ackErr
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && mediaErr != nil {
		err = errCallbackAudio
	}
	if err != nil {
		leg.close(s)
		return nil, 0, ringing, err
	}
	return leg, audio.payload, ringing, nil
}

func (s *Server) attachCallbackLeg(dialog *sipgo.DialogClientSession, peer callPeer, bridge *bridge) func() {
	s.mu.Lock()
	s.legs[dialog.ID] = callLeg{source: peer.source, transport: dialog.InviteRequest.Transport(), bridge: bridge, outgoing: dialog}
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.legs, dialog.ID)
		s.mu.Unlock()
	}
}
