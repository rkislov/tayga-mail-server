package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestDistributedAuthentication(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			var st storage.Driver
			if driver == "postgres" {
				st, _ = postgresfixture.Open(t)
			} else {
				var err error
				st, err = storage.Open(context.Background(), config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "auth.db")}})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { st.Close() })
			}
			exerciseDistributedAuthentication(t, st)
		})
	}
}

func exerciseDistributedAuthentication(t *testing.T, st storage.Driver) {
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, "auth")
	if err != nil {
		t.Fatal(err)
	}
	dom, err := st.CreateDomain(ctx, tenant.ID, "auth.test")
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: dom.ID, Email: "user@auth.test", LocalPart: "user", AuthSource: "local", PasswordHash: "unused", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	a := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	b := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	concurrentOne := func(t *testing.T, label string, operation func(int) error) {
		t.Helper()
		var count atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if err := operation(i); err == nil {
					count.Add(1)
				} else if !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, auth.ErrInvalidToken) && !errors.Is(err, auth.ErrInvalidCredentials) {
					t.Errorf("%s: unexpected error: %v", label, err)
				}
			}()
		}
		close(start)
		wg.Wait()
		if count.Load() != 1 {
			t.Fatalf("%s: got %d successful uses", label, count.Load())
		}
	}
	t.Run("refresh", func(t *testing.T) {
		old, err := a.Tokens.IssueTokens(ctx, user.ID)
		if err != nil {
			t.Fatal(err)
		}

		var winning atomic.Pointer[auth.TokenPair]
		concurrentOne(t, "refresh", func(i int) error {
			service := a.Tokens
			if i%2 == 1 {
				service = b.Tokens
			}
			next, err := service.Refresh(ctx, old.RefreshToken)
			if err == nil {
				winning.Store(next)
			}
			return err
		})
		if _, err := a.Tokens.ValidateAccessToken(ctx, old.AccessToken); !errors.Is(err, auth.ErrInvalidToken) {
			t.Fatalf("old access survived rotation: %v", err)
		}
		if _, err := b.Tokens.ValidateAccessToken(ctx, winning.Load().AccessToken); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("mfa-challenge", func(t *testing.T) {
		secret, err := auth.GenerateTOTPSecret()
		if err != nil {
			t.Fatal(err)
		}
		if err = st.UpsertUserMFA(ctx, &storage.UserMFA{UserID: user.ID, TOTPSecret: secret, TOTPEnabled: true, BackupCodes: "[]"}); err != nil {
			t.Fatal(err)
		}
		if err = st.CreateMFAChallenge(ctx, &storage.MFAChallenge{Token: "challenge", UserID: user.ID, ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		code := findValidTOTP(t, secret)
		concurrentOne(t, "MFA", func(i int) error {
			layer := a
			if i%2 == 1 {
				layer = b
			}
			_, err := layer.CompleteMFA(ctx, "challenge", code)
			return err
		})
	})
	t.Run("backup-code", func(t *testing.T) {
		previous, err := st.GetUserMFA(ctx, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		previous.BackupCodes = `["single-use-code-digest"]`
		if err = st.UpsertUserMFA(ctx, previous); err != nil {
			t.Fatal(err)
		}
		concurrentOne(t, "backup code CAS", func(int) error { return st.ConsumeMFABackupCode(ctx, previous, "[]") })
	})
	t.Run("webauthn", func(t *testing.T) {
		sess, err := st.CreateWebAuthnSession(ctx, &storage.WebAuthnSession{UserID: user.ID, Kind: "login", SessionJSON: "{}", ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		if err = st.ConsumeWebAuthnSession(ctx, sess.ID, "register", user.ID); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("wrong ceremony accepted: %v", err)
		}
		if err = st.ConsumeWebAuthnSession(ctx, sess.ID, "login", "other-user"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("wrong user accepted: %v", err)
		}
		concurrentOne(t, "WebAuthn ceremony", func(int) error { return st.ConsumeWebAuthnSession(ctx, sess.ID, "login", user.ID) })
	})
	t.Run("expired-and-disabled", func(t *testing.T) {
		expires := time.Now().In(time.FixedZone("test-offset", 3*3600)).Add(-time.Minute)
		if err := st.CreateMFAChallenge(ctx, &storage.MFAChallenge{Token: "expired-challenge", UserID: user.ID, ExpiresAt: expires}); err != nil {
			t.Fatal(err)
		}
		if err := st.ConsumeMFAChallenge(ctx, "expired-challenge", user.ID); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("expired MFA accepted: %v", err)
		}
		sess, err := st.CreateWebAuthnSession(ctx, &storage.WebAuthnSession{UserID: user.ID, Kind: "login", SessionJSON: "{}", ExpiresAt: expires})
		if err != nil {
			t.Fatal(err)
		}
		if err = st.ConsumeWebAuthnSession(ctx, sess.ID, "login", user.ID); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("expired WebAuthn accepted: %v", err)
		}
		pair, err := a.Tokens.IssueTokens(ctx, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err = st.UpdateUserEnabled(ctx, user.ID, false); err != nil {
			t.Fatal(err)
		}
		if _, err = b.Tokens.Refresh(ctx, pair.RefreshToken); !errors.Is(err, auth.ErrInvalidToken) {
			t.Fatalf("disabled user refreshed: %v", err)
		}
		if err = st.UpdateUserEnabled(ctx, user.ID, true); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("webauthn-counter", func(t *testing.T) {
		cred, err := st.CreateWebAuthnCredential(ctx, &storage.WebAuthnCredential{UserID: user.ID, CredentialID: "counter-test", CredentialJSON: "{}", SignCount: 10})
		if err != nil {
			t.Fatal(err)
		}
		cred.SignCount = 11
		if err = st.UpdateWebAuthnCredential(ctx, cred); err != nil {
			t.Fatal(err)
		}
		cred.SignCount = 10
		if err = st.UpdateWebAuthnCredential(ctx, cred); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("counter rollback accepted: %v", err)
		}
		stored, err := st.GetWebAuthnCredentialByCredID(ctx, "counter-test")
		if err != nil || stored.SignCount != 11 {
			t.Fatalf("counter regressed: %+v %v", stored, err)
		}
	})

	t.Run("oidc", func(t *testing.T) {
		var exchanges atomic.Int32
		var offlineUserinfo atomic.Bool
		var issuer *httptest.Server
		issuer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/.well-known/openid-configuration":
				json.NewEncoder(w).Encode(map[string]string{"authorization_endpoint": issuer.URL + "/authorize", "token_endpoint": issuer.URL + "/token", "userinfo_endpoint": issuer.URL + "/userinfo"})
			case "/token":
				exchanges.Add(1)
				json.NewEncoder(w).Encode(map[string]string{"access_token": "idp-token", "id_token": "unverified.eyJlbWFpbCI6InVzZXJAYXV0aC50ZXN0In0.signature"})
			case "/userinfo":
				if offlineUserinfo.Load() {
					http.Error(w, "unavailable", 503)
					return
				}
				json.NewEncoder(w).Encode(map[string]string{"sub": "subject", "email": user.Email})
			default:
				http.NotFound(w, r)
			}
		}))
		defer issuer.Close()
		oidcCfg := config.OIDCConfig{Domains: map[string]config.OIDCDomainConfig{"auth.test": {Enabled: true, Issuer: issuer.URL, ClientID: "test", RedirectURL: "https://tms.test/callback"}}}
		first := auth.NewOIDCClient(st, a.Tokens, oidcCfg)
		second := auth.NewOIDCClient(st, b.Tokens, oidcCfg)
		authURL, err := first.AuthURL(ctx, "auth.test")
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(authURL)
		if err != nil {
			t.Fatal(err)
		}
		state := parsed.Query().Get("state")
		var leaked int
		if err = st.DB().QueryRowContext(ctx, `SELECT count(*) FROM oidc_states WHERE token_hash=$1`, state).Scan(&leaked); err != nil || leaked != 0 {
			t.Fatalf("state stored in plaintext: %d %v", leaked, err)
		}
		concurrentOne(t, "OIDC callback across backends", func(int) error { _, _, err := second.HandleCallback(ctx, state, "code"); return err })
		if exchanges.Load() != 1 {
			t.Fatalf("IdP exchanged %d times", exchanges.Load())
		}
		offlineUserinfo.Store(true)
		unavailableURL, err := first.AuthURL(ctx, "auth.test")
		if err != nil {
			t.Fatal(err)
		}
		unavailable, _ := url.Parse(unavailableURL)
		if _, _, err = second.HandleCallback(ctx, unavailable.Query().Get("state"), "other-code"); err == nil {
			t.Fatal("unsigned ID token trusted after userinfo failed")
		}

		if err = st.CreateOIDCState(ctx, "expired", "auth.test", time.Now().Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err = st.ConsumeOIDCState(ctx, "expired"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("expired state accepted: %v", err)
		}
	})
}
