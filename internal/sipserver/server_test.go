package sipserver

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

type phone struct {
	t                   *testing.T
	conn, rtp           *net.UDPConn
	server              *net.UDPAddr
	number, email, pass string
	signaling           net.Conn
	wire                string
	stream              *bufio.Reader
}

func newPhone(t *testing.T, server *Server, number, email, pass string) *phone {
	t.Helper()
	listen := func() *net.UDPConn {
		conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	return &phone{t: t, conn: listen(), rtp: listen(), server: net.UDPAddrFromAddrPort(server.addr), number: number, email: email, pass: pass}
}

func (p *phone) sound() string {
	return fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=Test\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", p.rtp.LocalAddr().(*net.UDPAddr).Port)
}

func (p *phone) send(m sip.Message) {
	p.t.Helper()
	if p.signaling != nil {
		if _, err := io.WriteString(p.signaling, m.String()); err != nil {
			p.t.Fatal(err)
		}
		return
	}
	if _, err := p.conn.WriteToUDP([]byte(m.String()), p.server); err != nil {
		p.t.Fatal(err)
	}
}

func (p *phone) receive() sip.Message {
	p.t.Helper()
	return p.receiveWithin(4 * time.Second)
}

func (p *phone) receiveWithin(timeout time.Duration) sip.Message {
	p.t.Helper()
	if p.signaling != nil {
		_ = p.signaling.SetReadDeadline(time.Now().Add(timeout))
		var header strings.Builder
		length := 0
		for {
			line, err := p.stream.ReadString('\n')
			if err != nil {
				p.t.Fatal(err)
			}
			if strings.TrimSpace(line) == "" {
				if header.Len() == 0 {
					continue
				}
				header.WriteString(line)
				break
			}
			header.WriteString(line)
			name, value, ok := strings.Cut(line, ":")
			if ok && (strings.EqualFold(name, "Content-Length") || name == "l") {
				length, err = strconv.Atoi(strings.TrimSpace(value))
				if err != nil || length < 0 || length > 65536 {
					p.t.Fatal("invalid SIP content length")
				}
			}
		}
		wire := make([]byte, length)
		if _, err := io.ReadFull(p.stream, wire); err != nil {
			p.t.Fatal(err)
		}
		message, err := sip.ParseMessage(append([]byte(header.String()), wire...))
		if err != nil {
			p.t.Fatal(err)
		}
		return message
	}
	_ = p.conn.SetReadDeadline(time.Now().Add(timeout))
	buf := make([]byte, 8192)
	n, addr, err := p.conn.ReadFromUDP(buf)
	if err != nil {
		p.t.Fatal(err)
	}
	if addr.String() != p.server.String() {
		p.t.Fatalf("unexpected signaling source %s", addr)
	}
	m, err := sip.ParseMessage(buf[:n])
	if err != nil {
		p.t.Fatal(err)
	}
	return m
}

func (p *phone) response(code int) *sip.Response {
	p.t.Helper()
	for {
		m := p.receive()
		res, ok := m.(*sip.Response)
		if !ok {
			p.t.Fatalf("expected %d, received %s", code, strings.SplitN(m.String(), "\r\n", 2)[0])
		}
		if res.StatusCode == code {
			return res
		}
		if res.StatusCode >= 200 {
			p.t.Fatalf("expected %d, received %s", code, res.StartLine())
		}
	}
}

func (p *phone) request(method sip.RequestMethod) *sip.Request {
	p.t.Helper()
	return p.requestWithin(method, 4*time.Second)
}

func (p *phone) requestWithin(method sip.RequestMethod, timeout time.Duration) *sip.Request {
	p.t.Helper()
	m := p.receiveWithin(timeout)
	if req, ok := m.(*sip.Request); ok && req.Method == method {
		return req
	}
	p.t.Fatalf("expected %s, received %s", method, strings.SplitN(m.String(), "\r\n", 2)[0])
	return nil
}

func (p *phone) start(method sip.RequestMethod, target, contact string, body []byte) *sip.Request {
	p.t.Helper()
	var uri sip.Uri
	if err := sip.ParseUri(target, &uri); err != nil {
		p.t.Fatal(err)
	}
	req := sip.NewRequest(method, uri)
	local := fmt.Sprintf("sip:%s@%s", p.number, p.server)
	to := target
	if method == sip.REGISTER {
		to = local
	}
	addr := p.conn.LocalAddr().(*net.UDPAddr)
	transport := "UDP"
	if p.signaling != nil {
		transport = "TLS"
		if p.wire != "" {
			transport = p.wire
		}
	}
	via := &sip.ViaHeader{ProtocolName: "SIP", ProtocolVersion: "2.0", Transport: transport, Host: addr.IP.String(), Port: addr.Port, Params: sip.NewParams()}
	via.Params.Add("branch", "z9hG4bK"+storage.NewID())
	via.Params.Add("rport", "")
	req.AppendHeader(via)
	req.AppendHeader(sip.NewHeader("From", fmt.Sprintf("<%s>;tag=%s", local, storage.NewID())))
	req.AppendHeader(sip.NewHeader("To", "<"+to+">"))
	req.AppendHeader(sip.NewHeader("Call-ID", storage.NewID()))
	req.AppendHeader(&sip.CSeqHeader{SeqNo: 1, MethodName: method})
	req.AppendHeader(sip.NewHeader("Max-Forwards", "70"))
	if contact == "" {
		contact = "<sip:" + p.number + "@" + p.conn.LocalAddr().String() + ">"
	}
	req.AppendHeader(sip.NewHeader("Contact", contact))
	if len(body) > 0 {
		req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	}
	req.SetBody(body)
	return req
}

func (p *phone) authorize(req *sip.Request, algorithm string) *sip.Request {
	p.t.Helper()
	p.send(req)
	challenge := p.response(401)
	if req.Method == sip.INVITE {
		p.send(p.dialogRequest(sip.ACK, req, challenge, false))
	}
	for _, h := range challenge.GetHeaders("WWW-Authenticate") {
		c, err := digest.ParseChallenge(h.Value())
		if err != nil {
			p.t.Fatal(err)
		}
		if algorithm != c.Algorithm {
			continue
		}
		creds, err := digest.Digest(c, digest.Options{Method: req.Method.String(), URI: req.Recipient.String(), Username: p.email, Password: p.pass})
		if err != nil {
			p.t.Fatal(err)
		}
		req.Via().Params.Add("branch", "z9hG4bK"+storage.NewID())
		req.CSeq().SeqNo++
		req.AppendHeader(sip.NewHeader("Authorization", creds.String()))
		p.send(req)
		return req
	}
	p.t.Fatal("missing SIP Digest challenge for " + algorithm)
	return nil
}

func (p *phone) dialogRequest(method sip.RequestMethod, inv *sip.Request, res *sip.Response, confirmed bool) *sip.Request {
	p.t.Helper()
	target := inv.Recipient
	if confirmed {
		target = res.Contact().Address
	}
	req := sip.NewRequest(method, target)
	via := sip.HeaderClone(inv.Via()).(*sip.ViaHeader)
	if confirmed {
		via.Params.Add("branch", "z9hG4bK"+storage.NewID())
	}
	seq := inv.CSeq().SeqNo
	if method == sip.BYE {
		seq++
	}
	req.AppendHeader(via)
	req.AppendHeader(sip.HeaderClone(inv.From()))
	req.AppendHeader(sip.HeaderClone(res.To()))
	req.AppendHeader(sip.HeaderClone(inv.CallID()))
	req.AppendHeader(&sip.CSeqHeader{SeqNo: seq, MethodName: method})
	req.SetBody(nil)
	return req
}

func reply(inv *sip.Request, status int, reason, contact, body string) *sip.Response {
	res := sip.NewResponseFromRequest(inv, status, reason, []byte(body))
	res.To().Params.Add("tag", "endpoint-tag")
	if contact != "" {
		res.AppendHeader(sip.NewHeader("Contact", contact))
	}
	if body != "" {
		res.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	}
	return res
}

func (p *phone) hangUpIncoming(inv *sip.Request, accepted *sip.Response) *sip.Request {
	req := sip.NewRequest(sip.BYE, inv.Contact().Address)
	addr := p.conn.LocalAddr().(*net.UDPAddr)
	via := &sip.ViaHeader{ProtocolName: "SIP", ProtocolVersion: "2.0", Transport: "UDP", Host: addr.IP.String(), Port: addr.Port, Params: sip.NewParams()}
	via.Params.Add("branch", "z9hG4bK"+storage.NewID())
	via.Params.Add("rport", "")
	from := accepted.To().AsFrom()
	to := inv.From().AsTo()
	req.AppendHeader(via)
	req.AppendHeader(&from)
	req.AppendHeader(&to)
	req.AppendHeader(sip.HeaderClone(inv.CallID()))
	req.AppendHeader(&sip.CSeqHeader{SeqNo: 1, MethodName: sip.BYE})
	req.SetBody(nil)
	return req
}

func TestEmbeddedSIP(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "sip.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	testEmbeddedSIP(t, store)
}

func TestEmbeddedSIPPostgres(t *testing.T) {
	store, _ := postgresfixture.Open(t)
	testEmbeddedSIP(t, store)
}

func testEmbeddedSIP(t *testing.T, store storage.Driver) {
	ctx := t.Context()
	server, err := Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	addDomain := func(org, domain string) *storage.Domain {
		tenant, err := store.CreateTenant(ctx, org)
		if err != nil {
			t.Fatal(err)
		}
		d, err := store.CreateDomain(ctx, tenant.ID, domain)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	addPhone := func(d *storage.Domain, name, number string) (*phone, *storage.User) {
		u, err := store.CreateUser(ctx, &storage.User{TenantID: d.TenantID, DomainID: d.ID,
			Email: name + "@" + d.Name, LocalPart: name, AuthSource: "local", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		pass, err := Provision(ctx, store, u, number)
		if err != nil {
			t.Fatal(err)
		}
		return newPhone(t, server, number, u.Email, pass), u
	}
	local := addDomain("local", "local.test")
	sibling, err := store.CreateDomain(ctx, local.TenantID, "sibling.test")
	if err != nil {
		t.Fatal(err)
	}
	other := addDomain("external", "other.test")
	caller, user := addPhone(local, "caller", "101")
	callee, calleeUser := addPhone(sibling, "callee", "102")
	foreign, _ := addPhone(other, "foreign", "102")
	addPhone(other, "onlyremote", "103")
	if _, err := Provision(ctx, store, user, "102"); err == nil {
		t.Fatal("same-organization duplicate extension was accepted")
	}
	for i, p := range []*phone{caller, callee, foreign} {
		algorithm := "SHA-256"
		if i == 1 {
			algorithm = "MD5"
		}
		p.authorize(p.start(sip.REGISTER, "sip:"+p.server.String(), "", nil), algorithm)
		if got := p.response(200).Contact(); got == nil || !got.Params.Has("expires") {
			t.Fatal("REGISTER did not return contact lifetime")
		}
	}
	call := func(p *phone, extension string) *sip.Request {
		return p.authorize(p.start(sip.INVITE, "sip:"+extension+"@"+p.server.String(), "", []byte(p.sound())), "SHA-256")
	}
	bad := call(caller, "103")
	caller.send(caller.dialogRequest(sip.ACK, bad, caller.response(404), false))
	for i, pair := range [][2]*phone{{caller, callee}, {callee, caller}} {
		from, to := pair[0], pair[1]
		inv := call(from, to.number)
		out := to.request(sip.INVITE)
		if string(out.Body()) != from.sound() || out.From().Address.User != from.number || out.GetHeader("Authorization") != nil {
			t.Fatal("invalid offer, caller identity, or credentials leaked on second leg")
		}
		to.send(reply(out, 180, "Ringing", "", ""))
		from.response(180)
		accepted := reply(out, 200, "OK", "<sip:"+to.number+"@"+to.conn.LocalAddr().String()+">", to.sound())
		to.send(accepted)
		to.request(sip.ACK)
		connected := from.response(200)
		if string(connected.Body()) != to.sound() {
			t.Fatalf("SDP answer changed: %q", connected.Body())
		}
		from.send(from.dialogRequest(sip.ACK, inv, connected, true))
		assertDirectAudio(t, from, to)
		assertDirectAudio(t, to, from)
		if i == 0 {
			from.send(from.dialogRequest(sip.BYE, inv, connected, true))
			from.response(200)
			to.send(reply(to.request(sip.BYE), 200, "OK", "", ""))
		} else {
			to.send(to.hangUpIncoming(out, accepted))
			to.response(200)
			from.send(reply(from.request(sip.BYE), 200, "OK", "", ""))
		}
		deadline := time.Now().Add(time.Second)
		for {
			server.mu.Lock()
			busy := server.busy[user.ID] > 0
			server.mu.Unlock()
			if !busy {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("call still holds extensions after BYE")
			}
			time.Sleep(time.Millisecond)
		}
	}
	inv := call(caller, callee.number)
	out := callee.request(sip.INVITE)
	callee.send(reply(out, 180, "Ringing", "", ""))
	ringing := caller.response(180)
	cancel := caller.dialogRequest(sip.CANCEL, inv, ringing, false)
	cancel.RemoveHeader("To")
	cancel.AppendHeader(sip.HeaderClone(inv.To()))
	caller.send(cancel)
	caller.response(200)
	caller.send(caller.dialogRequest(sip.ACK, inv, caller.response(487), false))
	callee.send(reply(callee.request(sip.CANCEL), 200, "OK", "", ""))
	callee.send(reply(out, 487, "Request Terminated", "", ""))
	callee.request(sip.ACK)

	deadline := time.Now().Add(time.Second)
	for {
		journal, err := store.ListSIPCalls(context.Background(), local.TenantID, calleeUser.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(journal) == 3 {
			answered, canceled := 0, 0
			for _, call := range journal {
				if call.Status == 200 && call.AnsweredAt != 0 {
					answered++
				}
				if call.Status == 487 {
					canceled++
				}
			}
			if answered != 2 || canceled != 1 {
				t.Fatalf("unexpected call history %+v", journal)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("incomplete call history %+v", journal)
		}
		time.Sleep(time.Millisecond)
	}
	if err := store.DeleteSIPExtension(ctx, calleeUser.ID); err != nil {
		t.Fatal(err)
	}
	callee.authorize(callee.start(sip.REGISTER, "sip:"+callee.server.String(), "", nil), "SHA-256")
	callee.response(403)
	bad = call(caller, "102")
	caller.send(caller.dialogRequest(sip.ACK, bad, caller.response(404), false))
	_ = foreign.conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, _, err := foreign.conn.ReadFromUDP(make([]byte, 8192)); err == nil {
		t.Fatal("foreign organization received a call on duplicate extension")
	}
}

func assertDirectAudio(t *testing.T, from, to *phone) {
	t.Helper()
	// An RTP packet with payload type 0 (G.711 μ-law), sent to the SDP endpoint.
	packet := []byte{0x80, 0, 0, 1, 0, 0, 0, 1, 1, 2, 3, 4, 255}
	if _, err := from.rtp.WriteToUDP(packet, to.rtp.LocalAddr().(*net.UDPAddr)); err != nil {
		t.Fatal(err)
	}
	_ = to.rtp.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 128)
	n, addr, err := to.rtp.ReadFromUDP(buf)
	if err != nil || n != len(packet) || !strings.EqualFold(addr.String(), from.rtp.LocalAddr().String()) {
		t.Fatalf("direct RTP: bytes=%d source=%v error=%v", n, addr, err)
	}
}
