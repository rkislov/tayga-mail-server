package sipserver

import (
	"context"
	"time"

	"github.com/emiago/sipgo/sip"
)

// Use the normal in-dialog REFER path. The PBX validates the two legs and
// limits the target to an assigned extension in this tenant.
func (p *webPhone) transfer(ctx context.Context, r WebRequest) (WebState, error) {
	if !validExtension(r.Number) || r.Number == p.extension {
		return WebState{}, ErrWebRequest
	}
	p.mu.Lock()
	c := p.call
	if c == nil || c.State != "active" || c.ID != r.CallID || c.referring || c.ctx.Err() != nil || p.waiting != nil || c.Number == r.Number || !validExtension(c.Number) {
		p.mu.Unlock()
		return WebState{}, ErrWebConflict
	}
	var send func(context.Context, sip.RequestMethod, ...sip.Header) (*sip.Response, error)
	if out := c.out; out != nil && out.InviteResponse.Contact() != nil {
		send = dialogForward(out.InviteResponse.Contact().Address, out.Do)
	} else if in := c.in; in != nil && in.InviteRequest.Contact() != nil {
		send = dialogForward(in.InviteRequest.Contact().Address, in.Do)
	}
	if send == nil {
		p.mu.Unlock()
		return WebState{}, ErrWebConflict
	}
	c.referring = true
	p.mu.Unlock()
	defer func() { p.mu.Lock(); c.referring = false; p.mu.Unlock() }()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	uri := p.s.localIdentity(r.Number)
	res, err := send(ctx, sip.REFER, sip.NewHeader("Refer-To", "<"+uri.String()+">"), sip.NewHeader("Refer-Sub", "false"))
	if err != nil || res == nil || !res.IsSuccess() {
		return WebState{}, ErrWebConflict
	}
	c.cancel()
	return p.state(), nil
}

func (p *webPhone) receiveTransfer(req *sip.Request, tx sip.ServerTransaction) {
	h := req.GetHeader("Refer-To")
	if req.Source() != p.s.addr.String() || h == nil || req.CSeq() == nil {
		respond(req, tx, 403, "Forbidden")
		return
	}
	var uri sip.Uri
	var params sip.HeaderParams
	if _, err := sip.ParseAddressValue(h.Value(), &uri, &params); err != nil || !validExtension(uri.User) || uri.User == p.extension {
		respond(req, tx, 400, "Invalid target")
		return
	}
	p.s.mu.Lock()
	ticket := p.s.transfers[p.userID]
	p.s.mu.Unlock()
	if ticket.target != uri.User || !time.Now().Before(ticket.expiry) {
		respond(req, tx, 403, "No transfer")
		return
	}
	inID, _ := sip.DialogIDFromRequestUAS(req)
	outID, _ := sip.DialogIDFromRequestUAC(req)
	p.mu.Lock()
	c := p.call
	if c == nil || c.State != "active" || c.referring || c.ctx.Err() != nil || p.waiting != nil ||
		!((c.in != nil && c.in.ID == inID) || (c.out != nil && c.out.ID == outID)) {
		p.mu.Unlock()
		respond(req, tx, 481, "No active call")
		return
	}
	// Detach before accepting so a late BYE cannot tear down the new leg.
	c.in, c.out = nil, nil
	c.State = "connecting"
	c.VideoRoom, c.VideoPeer = "", ""
	p.mu.Unlock()
	respond(req, tx, 202, "Accepted", sip.NewHeader("Refer-Sub", "false"))
	c.redirect <- uri.User
}

func (p *webPhone) retarget(c *webCall, m *webMedia, number string) {
	m.target.Store(nil)
	name := p.s.phoneName(p.tenantID, p.userID, "", number)
	p.mu.Lock()
	c.WebCallState = WebCallState{ID: c.ID, Direction: "outbound", Number: number, Name: name, State: "dialing"}
	p.mu.Unlock()
}
