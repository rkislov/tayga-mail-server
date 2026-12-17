package auth

import (
	"context"
	"errors"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

// Corporate SSO can only claim a pre-provisioned LDAP identity in that domain.
// Neither an assertion nor a Kerberos realm can provision or elevate a local user.
func (l *Layer) corporateUser(ctx context.Context, domain, email string) (*storage.User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	name, suffix, ok := strings.Cut(email, "@")
	if !ok || name == "" || suffix != domain || strings.ContainsAny(name, " /\\\r\n\x00") || !l.dir.EnabledFor(domain) {
		return nil, ErrInvalidCredentials
	}
	if _, ok := l.Corporate[domain]; !ok {
		return nil, ErrUnsupportedSource
	}
	u, err := l.Store.GetUserByEmail(ctx, email)
	if err != nil || u.AuthSource != "ldap" || !strings.EqualFold(u.Email, email) || !u.Enabled {
		return nil, ErrInvalidCredentials
	}
	dom, err := l.Store.GetDomainByName(ctx, domain)
	if err != nil || dom.ID != u.DomainID || dom.TenantID != u.TenantID {
		return nil, ErrInvalidCredentials
	}
	if err = l.dir.check(ctx, u, true); err != nil {
		return nil, err
	}
	return u, nil
}

func (l *Layer) LoginWithCorporateIdentity(ctx context.Context, domain, email string) (*LoginResult, error) {
	u, e := l.corporateUser(ctx, domain, email)
	if e != nil {
		return nil, e
	}
	return l.finishPrimaryLogin(ctx, u)
}

func (l *Layer) protocolIdentity(ctx context.Context, domain, email string) (*storage.User, error) {
	u, e := l.corporateUser(ctx, domain, email)
	if e != nil {
		return nil, e
	}
	if l.mfaCfg.RequireTokenForMFAUsers {
		m, e := l.Store.GetUserMFA(ctx, u.ID)
		if e != nil && !errors.Is(e, storage.ErrNotFound) {
			return nil, e
		}
		if m != nil && m.TOTPEnabled {
			return nil, ErrMFARequired
		}
	}
	return u, nil
}
