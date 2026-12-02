package sipserver

import (
	"context"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
)

type transferTicket struct {
	target string
	expiry time.Time
}

func dialogForward(target sip.Uri, send func(context.Context, *sip.Request) (*sip.Response, error)) func(context.Context, sip.RequestMethod, ...sip.Header) (*sip.Response, error) {
	return func(ctx context.Context, method sip.RequestMethod, headers ...sip.Header) (*sip.Response, error) {
		req := sip.NewRequest(method, target)
		for _, header := range headers {
			req.AppendHeader(header)
		}
		req.SetBody(nil)
		return send(ctx, req)
	}
}

func (s *Server) refer(req *sip.Request, tx sip.ServerTransaction) {
	leg := s.findLeg(req)
	if leg.forward == nil {
		respond(req, tx, 403, "Transfer Unavailable")
		return
	}
	if leg.incoming != nil && leg.incoming.LoadState() != sip.DialogStateConfirmed || leg.outgoing != nil && leg.outgoing.LoadState() != sip.DialogStateConfirmed {
		respond(req, tx, 491, "Request Pending")
		return
	}
	header := req.GetHeader("Refer-To")
	var target sip.Uri
	var params sip.HeaderParams
	if header == nil {
		respond(req, tx, 400, "No Refer-To")
		return
	}
	if _, err := sip.ParseAddressValue(header.Value(), &target, &params); err != nil || !validExtension(target.User) || len(target.Headers) != 0 {
		respond(req, tx, 403, "Internal Blind Transfer Required")
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 4*time.Second)
	defer cancel()
	if _, err := s.findExtension(ctx, leg.tenantID, target.User); err != nil {
		respond(req, tx, 404, "Extension Not Found")
		return
	}
	uri := s.localIdentity(target.User)
	ticket := transferTicket{target.User, time.Now().Add(20 * time.Second)}
	s.mu.Lock()
	s.transfers[leg.transferUser] = ticket
	s.mu.Unlock()
	res, err := leg.forward(ctx, sip.REFER, sip.NewHeader("Refer-To", "<"+uri.String()+">"), sip.NewHeader("Refer-Sub", "false"))
	if err != nil || res == nil || !res.IsSuccess() {
		s.mu.Lock()
		if s.transfers[leg.transferUser] == ticket {
			delete(s.transfers, leg.transferUser)
		}
		s.mu.Unlock()
		respond(req, tx, 480, "Transfer Rejected")
		return
	}
	respond(req, tx, 202, "Accepted", sip.NewHeader("Refer-Sub", "false"))
}

func (s *Server) receiveDigit(req *sip.Request, tx sip.ServerTransaction) {
	leg := s.findLeg(req)
	if leg.digits == nil {
		respond(req, tx, 481, "No Voice Menu")
		return
	}
	for _, line := range strings.Split(string(req.Body()), "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		value = strings.TrimSpace(value)
		if strings.EqualFold(strings.TrimSpace(key), "Signal") && len(value) == 1 && strings.Contains("0123456789*#", value) {
			select {
			case leg.digits <- value[0]:
			default:
			}
			respond(req, tx, 200, "OK")
			return
		}
	}
	respond(req, tx, 400, "Invalid DTMF Signal")
}
