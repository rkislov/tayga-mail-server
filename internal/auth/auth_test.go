package auth_test

import (
	"context"
	"errors"
	"testing"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/storage"
)

func TestArgon2idRoundTrip(t *testing.T) {
	h := auth.Argon2id{}
	encoded, err := h.Hash("secret-password")
	if err != nil {
		t.Fatal(err)
	}
	ok, err := h.Verify(encoded, "secret-password")
	if err != nil || !ok {
		t.Fatalf("verify failed: ok=%v err=%v", ok, err)
	}
	ok, err = h.Verify(encoded, "wrong")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected mismatch")
	}
}

type directoryUserStore struct{ storage.Driver }

func (directoryUserStore) GetUserByEmail(_ context.Context, email string) (*storage.User, error) {
	return &storage.User{Email: email, AuthSource: "ldap", Enabled: true}, nil
}

type directoryProbe struct{ calls int }

func (p *directoryProbe) Authenticate(_ context.Context, _, _, _ string) (*storage.User, error) {
	p.calls++
	return nil, auth.ErrInvalidCredentials
}

func TestRetiredDevicePasswordNeverSentToDirectory(t *testing.T) {
	probe := &directoryProbe{}
	layer := &auth.Layer{Store: directoryUserStore{}, LDAP: probe}
	ctx := context.Background()
	const email, scoped = "test@example.com", "tayga-xmpp.device.secret"
	if _, err := layer.Authenticate(ctx, email, scoped); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatal(err)
	}
	if _, err := layer.LoginWithPassword(ctx, email, scoped); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatal(err)
	}
	if probe.calls != 0 {
		t.Fatal("retired credential forwarded to LDAP")
	}
	_, _ = layer.Authenticate(ctx, email, "regular password")
	if probe.calls != 1 {
		t.Fatal("ordinary LDAP authentication was blocked")
	}
}
