package sipserver

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/sdp/v3"
	"github.com/tayga/tms/internal/storage"
)

const pickupCode = "*8"

type ringingPickup struct {
	tenantID, callerID, calleeID string
	formats                      []string
	ctx                          context.Context
	cancel                       context.CancelFunc
	request                      *sip.Request
	relay                        *mediaRelay
	closed                       bool
	picked                       *pickupRequest
}

type pickupRequest struct {
	line      *storage.SIPExtension
	in        *sipgo.DialogServerSession
	trace     sip.ServerTransaction
	offer     relayOffer
	peer      mediaPeer
	relay     *mediaRelay
	ownsRelay bool
	format    string
	done      chan struct{}
}

func pickupFormats(body []byte) []string {
	var session sdp.SessionDescription
	if session.Unmarshal(body) != nil {
		return nil
	}
	audio, err := trunkAudio(&session)
	if err != nil {
		return nil
	}
	for _, direction := range []string{"inactive", "sendonly", "recvonly"} {
		if _, ok := audio.Attribute(direction); ok {
			return nil
		}
		if _, ok := session.Attribute(direction); ok {
			return nil
		}
	}
	var formats []string
	for _, format := range audio.MediaName.Formats {
		if format == "0" || format == "8" || format == "9" {
			formats = append(formats, format)
		}
	}
	return formats
}

func (s *Server) markRingingPickup(call *ringingPickup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ringingPickups[call.tenantID] = append(s.ringingPickups[call.tenantID], call)
}

func (s *Server) endRingingPickup(call *ringingPickup) *pickupRequest {
	if call == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !call.closed {
		call.closed = true
		pending := slices.DeleteFunc(s.ringingPickups[call.tenantID], func(other *ringingPickup) bool { return other == call })
		if len(pending) == 0 {
			delete(s.ringingPickups, call.tenantID)
		} else {
			s.ringingPickups[call.tenantID] = pending
		}
	}
	return call.picked
}

func (s *Server) findRingingPickup(line *storage.SIPExtension, formats []string) (*ringingPickup, string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	groups := s.routing.active.Load().pickupGroups[line.TenantID]
	if len(groups[line.UserID]) == 0 {
		return nil, "", sip.StatusForbidden
	}
	status := sip.StatusTemporarilyUnavailable
	for _, call := range s.ringingPickups[line.TenantID] {
		if call.picked != nil || call.ctx.Err() != nil || call.callerID == line.UserID || call.calleeID == line.UserID ||
			!sharePickupGroup(groups, line.UserID, call.calleeID) {
			continue
		}
		for _, format := range call.formats {
			if slices.Contains(formats, format) {
				return call, format, 0
			}
		}
		status = sip.StatusNotAcceptableHere
	}
	return nil, "", status
}

func (s *Server) claimRingingPickup(call *ringingPickup, picker *pickupRequest) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	groups := s.routing.active.Load().pickupGroups[call.tenantID]
	if call.closed || call.picked != nil || call.ctx.Err() != nil || picker.in.Context().Err() != nil ||
		!sharePickupGroup(groups, picker.line.UserID, call.calleeID) {
		return false
	}
	call.picked = picker
	call.cancel()
	return true
}

func (s *Server) servePickup(req *sip.Request, tx sip.ServerTransaction, caller *storage.SIPExtension) {
	formats := pickupFormats(req.Body())
	if len(formats) == 0 {
		respond(req, tx, sip.StatusNotAcceptableHere, "G.711 or G.722 Audio Required")
		return
	}
	if !s.reserve(caller.UserID, "") {
		respond(req, tx, sip.StatusBusyHere, "Busy Here")
		return
	}
	defer s.releaseUser(caller.UserID)
	from, err := flowURI(req.Contact().Address.User, req.Source(), req.Transport())
	addr, addrErr := netip.ParseAddrPort(req.Source())
	if err != nil || addrErr != nil {
		respond(req, tx, sip.StatusBadRequest, "Bad Source Address")
		return
	}
	copyReq := req.Clone()
	for copyReq.RemoveHeader("Record-Route") {
	}
	copyReq.Contact().Address = from
	in, err := s.phoneDialogs(req.Transport()).ReadInvite(dialogInvite(copyReq), tx)
	if err != nil {
		respond(req, tx, sip.StatusBadRequest, "Invalid INVITE")
		return
	}
	defer in.Close()
	if in.Respond(sip.StatusTrying, "Trying", nil) != nil {
		return
	}
	for in.Context().Err() == nil && s.ctx.Err() == nil {
		call, format, status := s.findRingingPickup(caller, formats)
		if call == nil {
			switch status {
			case sip.StatusForbidden:
				_ = in.Respond(status, "Call Pickup Group Required", nil)
			case sip.StatusNotAcceptableHere:
				_ = in.Respond(status, "No Common Audio Codec", nil)
			default:
				_ = in.Respond(status, "No Ringing Calls In Pickup Group", nil)
			}
			return
		}
		picker := &pickupRequest{line: caller, in: in, trace: tx, format: format, relay: call.relay,
			peer: mediaPeer{ip: addr.Addr()}, done: make(chan struct{})}
		if code := s.preparePickup(call, picker, req); code != 0 {
			if code == sip.StatusServiceUnavailable {
				_ = in.Respond(code, "Media Resources Unavailable", nil)
			} else {
				_ = in.Respond(code, "Unsupported Pickup Media", nil)
			}
			return
		}
		if s.claimRingingPickup(call, picker) {
			<-picker.done
			if picker.ownsRelay {
				picker.relay.close()
			}
			return
		}
		if picker.ownsRelay {
			picker.relay.close()
		}
	}
}

func (s *Server) preparePickup(call *ringingPickup, picker *pickupRequest, req *sip.Request) int {
	if picker.relay == nil {
		relay, err := s.voiceRelay(call.request, nil, req.Source())
		if err != nil {
			return sip.StatusServiceUnavailable
		}
		picker.relay, picker.ownsRelay = relay, true
		origin := &relay.ends[0]
		origin.setSecure(securePhone(call.request.Transport()))
		offer, err := relay.readOffer(call.request.Body(), origin.peer)
		if err != nil || origin.applyOffer(offer) != nil {
			relay.close()
			return sip.StatusNotAcceptableHere
		}
	}
	offer, err := picker.relay.readOffer(req.Body(), picker.peer)
	end := &mediaEnd{peer: picker.peer, secure: securePhone(req.Transport())}
	if err != nil || end.acceptSDP(offer.audio, offer.session.Attributes) != nil {
		if picker.ownsRelay {
			picker.relay.close()
		}
		return sip.StatusNotAcceptableHere
	}
	picker.offer = offer
	return 0
}

// The offer handler owns the handoff so the original final response and a pickup
// cannot both establish a conversation with the caller.
func (s *Server) connectPickup(ctx context.Context, tx sip.ServerTransaction, in *sipgo.DialogServerSession, record *storage.SIPCall, voice *tenantVoice, picker *pickupRequest) bool {
	defer close(picker.done)
	if ctx.Err() != nil || picker.in.Context().Err() != nil {
		if in != nil && ctx.Err() == nil {
			record.Status = sip.StatusTemporarilyUnavailable
			_ = in.Respond(record.Status, "Call No Longer Available", nil)
		}
		_ = picker.in.Respond(sip.StatusTemporarilyUnavailable, "Call No Longer Available", nil)
		return false
	}
	relay := picker.relay
	end := &relay.ends[1]
	end.peer = picker.peer
	end.setSecure(securePhone(s.inboundTransport(picker.in)))
	if err := end.applyOffer(picker.offer); err != nil {
		if in != nil {
			record.Status = sip.StatusNotAcceptableHere
			_ = in.Respond(record.Status, "Unsupported Pickup Media", nil)
		}
		_ = picker.in.Respond(sip.StatusNotAcceptableHere, "Unsupported Pickup Media", nil)
		return false
	}
	traceRoute(picker.trace, "call_pickup", record.CalleeExtension, "")
	bridge := &bridge{ended: make(chan bool, 1)}
	pickerLeg := s.pickupLeg(picker.in, bridge)
	s.mu.Lock()
	if in != nil {
		origin := s.pickupLeg(in, bridge)
		if record.Direction == "" {
			origin.tenantID, pickerLeg.tenantID = record.TenantID, record.TenantID
			origin.transferUser, pickerLeg.transferUser = picker.line.UserID, record.CallerID
			origin.forward = dialogForward(picker.in.InviteRequest.Contact().Address, picker.in.Do)
			pickerLeg.forward = dialogForward(in.InviteRequest.Contact().Address, in.Do)
		}
		s.legs[in.ID] = origin
	}
	s.legs[picker.in.ID] = pickerLeg
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.legs, picker.in.ID)
		if in != nil {
			delete(s.legs, in.ID)
		}
		s.mu.Unlock()
	}()
	if in != nil {
		if err := in.RespondSDP(relay.voiceSDP(0, picker.format, -1)); err != nil {
			if errors.Is(context.Cause(in.Context()), sip.ErrTransactionCanceled) {
				record.Status = sip.StatusRequestTerminated
			}
			_ = picker.in.Respond(sip.StatusTemporarilyUnavailable, "Call No Longer Available", nil)
			return false
		}
	}
	answer := sip.NewSDPResponseFromRequest(picker.in.InviteRequest, relay.voiceSDP(1, picker.format, -1))
	identity := sip.FromHeader{Address: s.localIdentity(record.CallerExtension),
		DisplayName: s.phoneName(record.TenantID, picker.line.UserID, record.CallerID, record.CallerExtension)}
	answer.AppendHeader(sip.NewHeader("P-Asserted-Identity", identity.Value()))
	if err := picker.in.WriteResponse(answer); err != nil {
		if in != nil {
			s.endLeg(in.Bye)
		}
		return false
	}
	record.CalleeID, record.CalleeExtension = picker.line.UserID, picker.line.Number
	record.Status, record.AnsweredAt = sip.StatusOK, time.Now().Unix()
	traceRoute(tx, "call_pickup", record.CalleeExtension, record.Trunk)
	tracePeerCallID(tx, picker.in.InviteRequest.CallID())
	traceMedia(tx, relay)
	revoked, untrack := s.trackCall(record)
	defer untrack()
	defer s.startConversation(record, nil)()
	if voice != nil && voice.recording {
		defer s.recordConversation(record, relay)()
	}

	timer := time.NewTimer(maxCallTime)
	defer timer.Stop()
	select {
	case <-revoked:
		s.endLeg(picker.in.Bye)
		if in != nil {
			s.endLeg(in.Bye)
		}
	case originEnded := <-bridge.ended:
		if originEnded {
			s.endLeg(picker.in.Bye)
		} else if in != nil {
			s.endLeg(in.Bye)
		}
	case <-picker.in.Context().Done():
		if in != nil && in.Context().Err() == nil {
			s.endLeg(in.Bye)
		}
	case <-ctx.Done():
		if s.ctx.Err() == nil {
			s.endLeg(picker.in.Bye)
		}
	case <-timer.C:
		s.endLeg(picker.in.Bye)
		if in != nil {
			s.endLeg(in.Bye)
		}
	case <-s.ctx.Done():
	}
	return true
}

func (s *Server) pickupLeg(in *sipgo.DialogServerSession, bridge *bridge) callLeg {
	return callLeg{source: in.InviteRequest.Source(), transport: s.inboundTransport(in), bridge: bridge, incoming: in}
}
