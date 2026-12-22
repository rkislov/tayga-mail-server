package sipserver

import (
	"context"
	"crypto/hmac"
	"errors"
	"strconv"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
)

func (p *webPhone) outgoing(c *webCall, m *webMedia) {
	defer m.close()
	status := p.routeWebCall(c, m)
	c.cancel()
	p.update(c, "ended", status)
}

// A blind transfer replaces only the SIP dialog. The same browser media
// connection and call ID survive across legs, including mute and hangup.
func (p *webPhone) routeWebCall(c *webCall, m *webMedia) int {
	for {
		status, next := p.outgoingLeg(c, m)
		if next == "" || c.ctx.Err() != nil {
			return status
		}
		p.retarget(c, m, next)
	}
}
func (p *webPhone) outgoingLeg(c *webCall, m *webMedia) (status int, next string) {
	status = 503
	select {
	case <-p.ready:
	case <-c.ctx.Done():
		status = 487
		return
	}
	req := sip.NewRequest(sip.INVITE, p.s.localIdentity(c.Number))
	from := &sip.FromHeader{Address: p.s.localIdentity(p.extension), Params: sip.NewParams()}
	from.Params.Add("tag", storage.NewID())
	req.AppendHeader(from)
	req.AppendHeader(sip.NewHeader(webSIPHeader, p.key))
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetDestination(p.s.addr.String())
	req.SetBody(m.offer("0 8"))
	setup, cancel := context.WithTimeout(c.ctx, 45*time.Second)
	defer cancel()
	out, err := p.dialogs.WriteInvite(setup, req)
	if err != nil {
		return
	}
	defer out.Close()
	err = out.WaitAnswer(setup, sipgo.AnswerOptions{OnResponse: func(res *sip.Response) error {
		if res.Source() != p.s.addr.String() {
			return errors.New("unexpected SIP source")
		}
		if res.StatusCode == 180 || res.StatusCode == 183 {
			if audio, err := parsePhoneAudio(res.Body(), true); err == nil {
				m.target.Store(&audio)
			}
			p.update(c, "ringing", res.StatusCode)
		}
		return nil
	}})
	if err != nil {
		var rejection *sipgo.ErrDialogResponse
		if errors.As(err, &rejection) {
			status = rejection.Res.StatusCode
		} else if c.ctx.Err() != nil {
			status = 487
		} else {
			status = 480
		}
		return
	}
	p.mu.Lock()
	c.out = out
	p.mu.Unlock()
	if err := out.Ack(p.ctx); err != nil {
		return
	}
	audio, err := parsePhoneAudio(out.InviteResponse.Body(), true)
	if err != nil {
		status = 488
		p.hangup(out.Bye)
		return
	}
	m.target.Store(&audio)
	if req.Recipient.User == pickupCode {
		if identity := out.InviteResponse.GetHeader("P-Asserted-Identity"); identity != nil {
			var address sip.Uri
			var params sip.HeaderParams
			if name, err := sip.ParseAddressValue(identity.Value(), &address, &params); err == nil && address.User != "" {
				p.mu.Lock()
				c.Number, c.Name = address.User, name
				p.mu.Unlock()
			}
		}
	}
	if out.InviteResponse.Source() == p.s.addr.String() {
		p.mu.Lock()
		c.setVideoPeer(out.InviteResponse.GetHeader(webVideoPeerHeader))
		p.mu.Unlock()
	}
	status = 200
	p.update(c, "active", 200)
	next = p.wait(c, out.Bye)
	return
}

func (p *webPhone) incoming(req *sip.Request, tx sip.ServerTransaction) {
	h := req.GetHeader(webSIPHeader)
	if req.Source() != p.s.addr.String() || h == nil || !hmac.Equal([]byte(h.Value()), []byte(p.key)) {
		respond(req, tx, 403, "Forbidden")
		return
	}
	if req.From() == nil || req.To() == nil || req.CallID() == nil || req.CSeq() == nil || req.Recipient.User != p.extension {
		respond(req, tx, 400, "Bad Request")
		return
	}
	if req.To().Params.Has("tag") {
		respond(req, tx, 488, "Media Renegotiation Unsupported")
		return
	}
	if !validOffer(req, tx) {
		return
	}
	audio, err := parsePhoneAudio(req.Body(), true)
	if err != nil {
		respond(req, tx, 488, "G.711 or G.722 Audio Required")
		return
	}
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		respond(req, tx, 480, "Temporarily Unavailable")
		return
	}
	p.jobs.Add(1)
	p.mu.Unlock()
	defer p.jobs.Done()
	waiting := req.GetHeader(webCallWaitingHeader) != nil
	c, err := p.newCall("inbound", req.From().Address.User, req.From().DisplayName, "ringing", waiting)
	if err != nil {
		respond(req, tx, 486, "Busy Here")
		return
	}
	status := 503
	defer func() { c.cancel(); p.update(c, "ended", status) }()
	in, err := p.dialogs.ReadInvite(req, tx)
	if err != nil {
		respond(req, tx, 400, "Invalid INVITE")
		return
	}
	defer in.Close()
	p.mu.Lock()
	c.in = in
	c.setVideoPeer(req.GetHeader(webVideoPeerHeader))
	p.mu.Unlock()
	if in.Respond(180, "Ringing", nil) != nil {
		return
	}
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	select {
	case m := <-c.accept:
		defer m.close()
		m.target.Store(&audio)
		if err := in.RespondSDP(m.offer(strconv.Itoa(int(audio.payload)))); err != nil {
			return
		}
		status = 200
		p.update(c, "active", 200)
		if target := p.wait(c, in.Bye); target != "" && c.ctx.Err() == nil {
			p.retarget(c, m, target)
			status = p.routeWebCall(c, m)
		}
	case <-in.Context().Done():
		status = 487
	case <-c.ctx.Done():
		status = 603
		_ = in.Respond(603, "Decline", nil)
	case <-timer.C:
		status = 480
		_ = in.Respond(480, "Temporarily Unavailable", nil)
	}
}

func (p *webPhone) wait(c *webCall, bye func(context.Context) error) (next string) {
	timer := time.NewTimer(maxCallTime)
	defer timer.Stop()
	select {
	case <-timer.C:
	case next = <-c.redirect:
	case <-c.ctx.Done():
	}
	if !c.remoteEnded.Load() {
		p.hangup(bye)
	}
	return
}

func (p *webPhone) hangup(bye func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = bye(ctx)
}

func (p *webPhone) ack(req *sip.Request, tx sip.ServerTransaction) {
	if req.Source() != p.s.addr.String() || req.CSeq() == nil {
		return
	}
	id, err := sip.DialogIDFromRequestUAS(req)
	if err != nil {
		return
	}
	p.mu.Lock()
	var dlg *sipgo.DialogServerSession
	for _, c := range []*webCall{p.call, p.waiting} {
		if c != nil && c.in != nil && c.in.ID == id {
			dlg = c.in
			break
		}
	}
	p.mu.Unlock()
	if dlg != nil {
		_ = dlg.ReadAck(req, tx)
	}
}

func (p *webPhone) bye(req *sip.Request, tx sip.ServerTransaction) {
	if req.Source() != p.s.addr.String() {
		respond(req, tx, 403, "Forbidden")
		return
	}
	if req.CSeq() == nil {
		respond(req, tx, 400, "Bad Request")
		return
	}
	inID, _ := sip.DialogIDFromRequestUAS(req)
	outID, _ := sip.DialogIDFromRequestUAC(req)
	p.mu.Lock()
	var c *webCall
	var handle func(*sip.Request, sip.ServerTransaction) error
	for _, candidate := range []*webCall{p.call, p.waiting} {
		if candidate == nil {
			continue
		}
		if candidate.in != nil && candidate.in.ID == inID {
			c, handle = candidate, candidate.in.ReadBye
			break
		}
		if candidate.out != nil && candidate.out.ID == outID {
			c, handle = candidate, candidate.out.ReadBye
			break
		}
	}
	p.mu.Unlock()
	if handle == nil {
		respond(req, tx, 481, "Call Does Not Exist")
		return
	}
	if handle(req, tx) != nil {
		respond(req, tx, 400, "Invalid BYE")
		return
	}
	c.remoteEnded.Store(true)
	c.cancel()
}
