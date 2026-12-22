package sipserver

import (
	"bufio"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/dtls/v3"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

func officePair(t *testing.T) (storage.Driver, string, map[string][2]string) {
	t.Helper()
	ctx := t.Context()
	st := newVoiceTestStore(t)
	tenant, err := st.CreateTenant(ctx, "office")
	if err != nil {
		t.Fatal(err)
	}
	dom, err := st.CreateDomain(ctx, tenant.ID, "office.test")
	if err != nil {
		t.Fatal(err)
	}
	users := map[string][2]string{}
	for _, n := range []string{"101", "102"} {
		u, e := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: dom.ID, Email: "line" + n + "@office.test", LocalPart: "line" + n, DisplayName: "Phone caller", Enabled: true})
		if e != nil {
			t.Fatal(e)
		}
		pw, e := Provision(ctx, st, u, n)
		if e != nil {
			t.Fatal(e)
		}
		users[n] = [2]string{u.Email, pw}
	}
	return st, tenant.ID, users
}
func TestOfficeSignaling(t *testing.T) {
	for _, proto := range []string{"TCP", "DTLS"} {
		t.Run(proto, func(t *testing.T) {
			st, _, lines := officePair(t)
			cert, key, roots := testSIPCertificate(t)
			cfg := config.SIPConfig{Listen: "127.0.0.1:0", TCPListen: "127.0.0.1:0", DTLSListen: "127.0.0.1:0", TLS: &config.SIPTLSConfig{Listen: "127.0.0.1:0", Host: "sip.test", CertFile: cert, KeyFile: key}}
			s, err := Start(t.Context(), cfg, "sip.test", st, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			connect := func(n string) *phone {
				p := newPhone(t, s, n, lines[n][0], lines[n][1])
				p.wire = proto
				var conn net.Conn
				if proto == "TCP" {
					p.server = net.UDPAddrFromAddrPort(s.tcpListener.Addr().(*net.TCPAddr).AddrPort())
					conn, err = net.DialTimeout("tcp4", p.server.String(), 2*time.Second)
				} else {
					p.server = s.dtls.LocalAddr().(*net.UDPAddr)
					conn, err = dtls.DialWithOptions("udp4", p.server, dtls.WithRootCAs(roots), dtls.WithServerName("sip.test"))
				}
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close() })
				p.signaling, p.stream = conn, bufio.NewReaderSize(conn, 16384)
				p.authorize(p.start(sip.REGISTER, "sip:"+p.server.String(), "", nil), "SHA-256")
				p.response(200)
				return p
			}
			a, b := connect("101"), connect("102")
			if proto == "DTLS" {
				checkSecureCall(t, a, b, proto)
				return
			}
			inv := a.authorize(a.start(sip.INVITE, "sip:102@"+a.server.String(), "", []byte(a.sound())), "SHA-256")
			out := b.request(sip.INVITE)
			if out.Via().Transport != "TCP" {
				t.Fatal("not TCP")
			}
			b.send(reply(out, 200, "OK", "<sip:102@"+b.signaling.LocalAddr().String()+";transport=tcp>", b.sound()))
			b.request(sip.ACK)
			accepted := a.response(200)
			a.send(a.dialogRequest(sip.ACK, inv, accepted, true))
			a.send(a.dialogRequest(sip.BYE, inv, accepted, true))
			a.response(200)
			b.send(reply(b.request(sip.BYE), 200, "OK", "", ""))
		})
	}
}
