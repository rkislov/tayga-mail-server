//go:build (linux || darwin) && (amd64 || arm64)

package auth

import (
	"bytes"
	"os"
	"testing"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/ldapfixture"
)

func TestKerberosPrincipal(t *testing.T) {
	for _, bad := range []string{"alice@OTHER.TEST", "alice/admin@CORP.TEST", "host$@CORP.TEST", "alice@corp.test", "alice@@CORP.TEST"} {
		if _, e := kerberosEmail(bad, "CORP.TEST", ldapfixture.Domain); e == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	s := new(Layer).NewGSSAPI("smtp", false, nil)
	if _, _, e := s.Next(nil); e == nil {
		t.Fatal("GSSAPI without TLS")
	}
}

// Run with a disposable CORP.TEST KDC, alice's test ticket cache and service keytab.
func TestKerberosIntegration(t *testing.T) {
	path := os.Getenv("TAYGA_TEST_KRB5_KEYTAB")
	if path == "" {
		t.Skip("requires isolated test Kerberos realm")
	}
	a := nativeGSS()
	if a == nil {
		t.Fatal("MIT Kerberos unavailable")
	}
	var init func(*uint32, uintptr, *uintptr, uintptr, *gssOID, uint32, uint32, uintptr, *gssBuf, uintptr, *gssBuf, *uint32, uintptr) uint32
	purego.RegisterLibFunc(&init, a.library, "gss_init_sec_context")
	st := ldapfixture.SQLite(t)
	u := ldapfixture.Seed(t, st, "alice", "ldap")
	cfg := ldapfixture.New(t).Config()
	p := cfg.Corporate[ldapfixture.Domain]
	p.Keytab = path
	cfg.Corporate[ldapfixture.Domain] = p
	l := corporateTestLayer(st, cfg)
	for _, service := range []string{"HTTP", "imap", "smtp"} {
		t.Run(service, func(t *testing.T) {
			var m, flags uint32
			var name uintptr
			krb := []byte{0x2a, 0x86, 0x48, 0x86, 0xf7, 0x12, 1, 2, 2, 1}
			oid := func(b []byte) *gssOID { return &gssOID{uint32(len(b)), unsafe.Pointer(&b[0])} }
			target := buffer([]byte(service + "/tayga.corp.test@CORP.TEST"))
			if a.importName(&m, &target, oid(krb), &name) != 0 {
				t.Fatal("import name", m)
			}
			defer a.releaseName(&m, &name)
			mech := oid(krb[:9])
			if service == "HTTP" {
				mech = oid([]byte{0x2b, 6, 1, 5, 5, 2})
			}
			sc := &gssContext{a: a}
			defer sc.close()
			step := func(input []byte, want uint32) []byte {
				in := buffer(input)
				var out gssBuf
				defer a.releaseBuffer(&m, &out)
				if rc := init(&m, 0, &sc.handle, name, mech, 2|4|8|32, 0, 0, &in, 0, &out, &flags, 0); rc != want {
					t.Fatalf("init rc %x minor %x", rc, m)
				}
				return out.copy()
			}
			token := step(nil, 1)
			if service == "HTTP" {
				email, reply, e := l.NegotiateHTTP(t.Context(), p, ldapfixture.Domain, token)
				if e != nil || email != u.Email {
					t.Fatal("SPNEGO", e)
				}
				step(reply, 0)
				if _, _, e = l.NegotiateHTTP(t.Context(), p, ldapfixture.Domain, token); e == nil {
					t.Fatal("replayed HTTP ticket")
				}
				return
			}
			var logged bool
			s := l.NewGSSAPI(service, true, func(v *storage.User) error { logged = u.ID == v.ID; return nil })
			if out, done, e := s.Next(nil); len(out) != 0 || done || e != nil {
				t.Fatal("initial continuation", e)
			}
			reply, done, e := s.Next(token)
			if done || e != nil {
				t.Fatal("accept", e)
			}
			ack := step(reply, 0)
			if service == "imap" && len(ack) == 0 {
				ack = token
			} // go-imap v1 empty response
			offer, done, e := s.Next(ack)
			if done || e != nil {
				t.Fatal("offer", e)
			}
			value, e := sc.unwrap(offer)
			if e != nil || !bytes.Equal(value, []byte{1, 0, 0, 0}) {
				t.Fatal("negotiation", e)
			}
			selection, e := sc.wrap(value)
			if e != nil {
				t.Fatal(e)
			}
			if _, done, e = s.Next(selection); e != nil || !done || !logged {
				t.Fatal("login", e)
			}
		})
	}
}
