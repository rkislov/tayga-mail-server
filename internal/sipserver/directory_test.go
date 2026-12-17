package sipserver

import (
	"context"
	"testing"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/ldapfixture"
)

func TestDirectorySIPRevocation(t *testing.T) {
	st := ldapfixture.SQLite(t)
	u := ldapfixture.Seed(t, st, "alice", "ldap")
	local := ldapfixture.Seed(t, st, "support", "local")
	srv := ldapfixture.New(t)
	cfg := srv.Config()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	layer := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	if err := layer.VerifyDirectory(ctx, u); err != nil {
		t.Fatal(err)
	}
	s := &Server{store: st, ctx: ctx, directory: layer, registrations: map[string]registration{}}
	attach := func(key string, u *storage.User) registration {
		s.mu.Lock()
		defer s.mu.Unlock()
		reg := registration{expires: time.Now().Add(time.Hour)}
		s.trackRegistration(u, key, &reg)
		s.registrations[key] = reg
		return reg
	}
	old := attach("one", u)
	current := attach("one", u)
	if err := layer.CloseSession(old.sessionID); err != nil {
		t.Fatal(err)
	}
	if reg, ok := s.lookupRegistration("one"); !ok || reg.sessionID != current.sessionID {
		t.Fatal("old registration erased new one")
	}
	attach("two", local)
	revoked, finish := s.trackCall(&storage.SIPCall{CallerID: local.ID, CalleeID: u.ID})
	defer finish()
	select {
	case <-revoked:
		t.Fatal("premature call termination")
	default:
	}
	srv.Disabled.Store(true)
	if err := layer.VerifyDirectory(ctx, u); err == nil {
		t.Fatal("LDAP block not seen")
	}
	layer.StartDirectoryWatch(ctx)
	select {
	case <-revoked:
	case <-time.After(2 * time.Second):
		t.Fatal("SIP call not interrupted")
	}
	deadline := time.Now().Add(time.Second)
	for {
		if _, ok := s.lookupRegistration("one"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("SIP registration not removed")
		}
		time.Sleep(time.Millisecond)
	}
	if _, ok := s.lookupRegistration("two"); !ok {
		t.Fatal("local phone removed")
	}
}
