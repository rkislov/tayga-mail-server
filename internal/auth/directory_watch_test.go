package auth

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/ldapfixture"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func corporateTestLayer(st storage.Driver, cfg *config.Config) *Layer {
	l := NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	l.Corporate = cfg.Corporate
	return l
}

func TestDirectoryRevocation(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { checkRevocation(t, ldapfixture.SQLite(t)) })
	t.Run("postgres", func(t *testing.T) { st, _ := postgresfixture.Open(t); checkRevocation(t, st) })
}

func checkRevocation(t *testing.T, st storage.Driver) {
	ctx := t.Context()
	const domain = ldapfixture.Domain
	const email = ldapfixture.Email
	u := ldapfixture.Seed(t, st, "alice", "ldap")
	local := ldapfixture.Seed(t, st, "admin", "local")
	a, b := ldapfixture.New(t), ldapfixture.New(t)
	cfg := a.Config()
	dc := cfg.LDAP.Domains[domain]
	dc.BackupURLs = []string{b.URL()}
	cfg.LDAP.Domains[domain] = dc
	l, r := corporateTestLayer(st, cfg), corporateTestLayer(st, cfg)
	if _, err := l.LoginWithCorporateIdentity(ctx, domain, local.Email); err == nil {
		t.Fatal("SSO claimed local user")
	}
	if _, err := l.LoginWithCorporateIdentity(ctx, "other.test", email); err == nil {
		t.Fatal("cross-domain identity")
	}
	if _, err := l.Authenticate(ctx, email, "wrong"); err == nil || a.Binds.Load() != 1 || b.Searches.Load() != 0 {
		t.Fatal("bind denial retried")
	}
	a.Disabled.Store(true)
	if _, err := l.LoginWithCorporateIdentity(ctx, domain, email); err == nil || b.Searches.Load() != 0 {
		t.Fatal("definitive denial retried")
	}
	a.Unavailable.Store(true)
	time.Sleep(2 * time.Millisecond)
	if _, err := l.Authenticate(ctx, email, "test-only"); err != nil || b.Binds.Load() != 1 {
		t.Fatal("backup bind", err)
	}
	result, err := l.LoginWithCorporateIdentity(ctx, domain, email)
	if err != nil || result.Tokens == nil {
		t.Fatal("login", err)
	}
	tok := result.Tokens
	if _, err := r.AuthenticateToken(ctx, email, tok.AccessToken); err != nil {
		t.Fatal(err)
	}
	if err = st.UpsertUserMFA(ctx, &storage.UserMFA{UserID: u.ID, TOTPEnabled: true, BackupCodes: "[]"}); err != nil {
		t.Fatal(err)
	}
	challenge, err := l.LoginWithCorporateIdentity(ctx, domain, email)
	if err != nil || !challenge.MFARequired || challenge.Tokens != nil {
		t.Fatal("MFA", err)
	}
	closed := make(chan struct{})
	r.TrackSession(u, "IMAP", "", "", "client", true, func() error { close(closed); return nil })
	r.TrackSession(local, "IMAP", "", "", "local", true, nil)
	req, cancel := context.WithCancel(ctx)
	defer cancel()
	defer r.TrackRequest(u, "DAV", "", "", "http", cancel)()
	if _, err = st.DB().Exec("UPDATE directory_access SET checked_ms=checked_ms-300000,valid_until_ms=valid_until_ms-300000"); err != nil {
		t.Fatal(err)
	}
	state, err := st.DirectoryState(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	b.Disabled.Store(true)
	if err = l.dir.refreshDomain(ctx, domain, dc); err != nil {
		t.Fatal(err)
	}
	if err = l.dir.confirm(ctx, u.ID, time.UnixMilli(state.Checked), true); !errors.Is(err, ErrUserDisabled) {
		t.Fatal("stale response", err)
	}
	r.closeRevoked(ctx)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("IMAP remained open")
	}
	if req.Err() == nil || r.ProtocolConnections("IMAP") != 1 {
		t.Fatal("request or local session")
	}
	if _, err = st.GetMFAChallenge(ctx, challenge.Challenge); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("stale MFA", err)
	}
	if _, err = r.AuthenticateToken(ctx, email, tok.AccessToken); err == nil {
		t.Fatal("old bearer")
	}
	if _, err = r.Tokens.Refresh(ctx, tok.RefreshToken); err == nil {
		t.Fatal("old refresh")
	}
	if _, err = l.Authenticate(ctx, email, "test-only"); err == nil {
		t.Fatal("cached credentials")
	}
	if _, err = r.Tokens.IssueTokens(ctx, u.ID); err == nil {
		t.Fatal("token issued for blocked account")
	}
	b.Disabled.Store(false)
	time.Sleep(2 * time.Millisecond)
	if _, err = l.LoginWithCorporateIdentity(ctx, domain, email); err != nil {
		t.Fatal("unlock", err)
	}
	if _, err = r.AuthenticateToken(ctx, email, tok.AccessToken); err == nil {
		t.Fatal("revived old bearer")
	}
	if _, err = l.dir.Authenticate(ctx, domain, email, "test-only"); err != nil || b.Binds.Load() != 2 {
		t.Fatal("expected new bind after unlock", err)
	}
}

func TestDirectoryOutage(t *testing.T) {
	st := ldapfixture.SQLite(t)
	u := ldapfixture.Seed(t, st, "alice", "ldap")
	srv := ldapfixture.New(t)
	cfg := srv.Config()
	l := corporateTestLayer(st, cfg)
	ctx := t.Context()
	result, err := l.LoginWithCorporateIdentity(ctx, ldapfixture.Domain, u.Email)
	if err != nil {
		t.Fatal(err)
	}
	if err = srv.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = st.DB().Exec("UPDATE directory_access SET valid_until_ms=1"); err != nil {
		t.Fatal(err)
	}
	if err = l.dir.refreshDomain(ctx, ldapfixture.Domain, cfg.LDAP.Domains[ldapfixture.Domain]); err == nil {
		t.Fatal("directory unavailable")
	}
	if _, err = l.AuthenticateToken(ctx, u.Email, result.Tokens.AccessToken); err == nil {
		t.Fatal("expired grant accepted")
	}
	l.closeRevoked(ctx)
	if _, err = st.GetOAuthTokenByRefresh(ctx, result.Tokens.RefreshToken); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("expired token persisted", err)
	}
	if directoryLease+time.Minute > 15*time.Minute {
		t.Fatal("revocation budget")
	}
}

func TestKerberosIMAPHandoff(t *testing.T) {
	ctx := t.Context()
	st := ldapfixture.SQLite(t)
	u := ldapfixture.Seed(t, st, "alice", "ldap")
	cfg := ldapfixture.New(t).Config()
	front, back := corporateTestLayer(st, cfg), corporateTestLayer(st, cfg)
	if _, err := front.IMAPHandoff(ctx, u); err == nil {
		t.Fatal("missing directory grant")
	}
	if _, err := front.protocolIdentity(ctx, ldapfixture.Domain, u.Email); err != nil {
		t.Fatal(err)
	}
	login := func(token []byte) bool {
		ok := false
		s := back.IMAPHandoffServer(ctx, func(v *storage.User) error { ok = v.ID == u.ID; return nil })
		_, done, err := s.Next(token)
		return err == nil && ok && done
	}
	ticket, err := front.IMAPHandoff(ctx, u)
	if err != nil || !login(ticket) || login(ticket) {
		t.Fatal("one-use exchange", err)
	}
	ticket, err = front.IMAPHandoff(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = back.AuthenticateToken(ctx, u.Email, string(ticket)); err == nil {
		t.Fatal("handoff accepted as OAuth")
	}
	if err = front.dir.confirm(ctx, u.ID, time.Now(), false); !errors.Is(err, ErrUserDisabled) {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if _, err = front.protocolIdentity(ctx, ldapfixture.Domain, u.Email); err != nil {
		t.Fatal(err)
	}
	if login(ticket) {
		t.Fatal("accepted handoff issued before block")
	}
}

// This opt-in acceptance check uses the production timers, a real SQL
// database, two independent registries and a loopback LDAP replica.
func TestDirectoryWatchWallClock(t *testing.T) {
	if os.Getenv("TAYGA_TEST_DIRECTORY_WATCH") != "1" {
		t.Skip("set TAYGA_TEST_DIRECTORY_WATCH=1 for the multi-minute test")
	}
	st, _ := postgresfixture.Open(t)
	u := ldapfixture.Seed(t, st, "alice", "ldap")
	primary, replica := ldapfixture.New(t), ldapfixture.New(t)
	cfg := primary.Config()
	dc := cfg.LDAP.Domains[ldapfixture.Domain]
	dc.BackupURLs = []string{replica.URL()}
	cfg.LDAP.Domains[ldapfixture.Domain] = dc
	first, second := corporateTestLayer(st, cfg), corporateTestLayer(st, cfg)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	result, err := first.LoginWithCorporateIdentity(ctx, ldapfixture.Domain, u.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = second.AuthenticateToken(ctx, u.Email, result.Tokens.AccessToken); err != nil {
		t.Fatal(err)
	}
	closed := make(chan time.Time, 1)
	second.TrackSession(u, "IMAP", "", "", "tcp", true, func() error { closed <- time.Now(); return nil })
	first.StartDirectoryWatch(ctx)
	second.StartDirectoryWatch(ctx)
	start := time.Now()
	replica.Disabled.Store(true)
	if err = primary.Close(); err != nil {
		t.Fatal(err)
	}
	t.Log("primary disconnected, replica account disabled")
	select {
	case at := <-closed:
		if elapsed := at.Sub(start); elapsed >= 15*time.Minute || replica.Searches.Load() == 0 {
			t.Fatal("revocation deadline or missing replica", elapsed)
		}
		t.Log("connection closed after", at.Sub(start).Round(time.Millisecond))
	case <-time.After(15 * time.Minute):
		t.Fatal("connection remained open")
	}
	if _, err = second.AuthenticateToken(ctx, u.Email, result.Tokens.AccessToken); err == nil {
		t.Fatal("bearer survived")
	}
	if _, err = first.Tokens.Refresh(ctx, result.Tokens.RefreshToken); err == nil {
		t.Fatal("refresh survived")
	}
}
