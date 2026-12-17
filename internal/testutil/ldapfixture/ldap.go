// Package ldapfixture provides a loopback directory for authentication tests.
package ldapfixture

import (
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

const Domain = "corp.test"
const Email = "alice@corp.test"

type Server struct {
	net.Listener
	Disabled, Unavailable atomic.Bool
	Searches, Binds       atomic.Int32
}

func SQLite(t *testing.T) storage.Driver {
	t.Helper()
	st, err := storage.Open(t.Context(), config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "auth.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func Seed(t *testing.T, st storage.Driver, name, source string) *storage.User {
	t.Helper()
	ctx := t.Context()
	d, err := st.GetDomainByName(ctx, Domain)
	if err == storage.ErrNotFound {
		tenant, e := st.CreateTenant(ctx, "Corp")
		if e != nil {
			t.Fatal(e)
		}
		d, err = st.CreateDomain(ctx, tenant.ID, Domain)
	}
	if err != nil {
		t.Fatal(err)
	}
	u, err := st.CreateUser(ctx, &storage.User{DomainID: d.ID, TenantID: d.TenantID, Email: name + "@" + Domain, LocalPart: name, AuthSource: source, Enabled: true, Roles: "user"})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func New(t *testing.T) *Server {
	t.Helper()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	s := &Server{Listener: l}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			go s.handle(c)
		}
	}()
	return s
}

func (s *Server) URL() string { return "ldap://" + s.Addr().String() }

func (s *Server) Config() *config.Config {
	cfg := config.Default()
	cfg.LDAP.Domains = map[string]config.LDAPDomainConfig{Domain: {Enabled: true, URL: s.URL(), BaseDN: "dc=corp,dc=test", BindDN: "cn=reader", BindPassword: "fixture", Filter: "(mail={email})", AttrName: "cn", AttrEmail: "mail", AccessFilter: "(objectClass=person)", Timeout: time.Second}}
	cfg.Corporate = map[string]config.CorporateDomain{Domain: {Host: "tayga.corp.test", Realm: "CORP.TEST"}}
	cfg.HTTP.PublicURL = "https://tayga.corp.test"
	return cfg
}

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(4 * time.Second))
	octet := func(v string) *ber.Packet {
		return ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, v, "")
	}
	for {
		msg, e := ber.ReadPacket(c)
		if e != nil {
			return
		}
		send := func(op *ber.Packet) {
			r := ber.NewSequence("")
			r.AppendChild(msg.Children[0])
			r.AppendChild(op)
			_, _ = c.Write(r.Bytes())
		}
		done := func(tag ber.Tag, code int64) {
			op := ber.Encode(ber.ClassApplication, ber.TypeConstructed, tag, nil, "")
			op.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagEnumerated, code, ""))
			op.AppendChild(octet(""))
			op.AppendChild(octet(""))
			send(op)
		}
		req := msg.Children[1]
		switch req.Tag {
		case 0:
			dn, pass := req.Children[1].Value, req.Children[2].Data.String()
			if dn == "cn=alice" {
				s.Binds.Add(1)
			}
			if (dn == "cn=reader" && pass == "fixture") || (dn == "cn=alice" && pass == "test-only") {
				done(1, 0)
			} else {
				done(1, 49)
			}
		case 3:
			s.Searches.Add(1)
			if s.Unavailable.Load() {
				done(5, 52)
				continue
			}
			code := "512"
			if s.Disabled.Load() {
				code = "514"
			}
			entry := ber.Encode(ber.ClassApplication, ber.TypeConstructed, 4, nil, "")
			entry.AppendChild(octet("cn=alice"))
			attrs := ber.NewSequence("")
			for k, v := range map[string]string{"mail": Email, "userAccountControl": code, "cn": "Alice"} {
				a := ber.NewSequence("")
				a.AppendChild(octet(k))
				values := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSet, nil, "")
				values.AppendChild(octet(v))
				a.AppendChild(values)
				attrs.AppendChild(a)
			}
			entry.AppendChild(attrs)
			send(entry)
			done(5, 0)
		default:
			return
		}
	}
}
