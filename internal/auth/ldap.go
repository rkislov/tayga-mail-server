package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

// Directory implements LDAPProvider with per-domain configs and JIT provisioning.
type Directory struct {
	Store storage.Driver
	Cfg   config.LDAPConfig
	cache *authCache
}

func NewDirectory(store storage.Driver, cfg config.LDAPConfig) *Directory {
	return &Directory{
		Store: store,
		Cfg:   cfg,
		cache: newAuthCache(cfg.CacheTTL),
	}
}

// EnabledFor reports whether LDAP is configured for the domain.
func (d *Directory) EnabledFor(domain string) bool {
	if d == nil {
		return false
	}
	dc, ok := d.domainConfig(domain)
	return ok && dc.Enabled
}

func (d *Directory) domainConfig(domain string) (config.LDAPDomainConfig, bool) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if d.Cfg.Domains == nil {
		return config.LDAPDomainConfig{}, false
	}
	dc, ok := d.Cfg.Domains[domain]
	return dc, ok
}

// Authenticate verifies credentials against the domain LDAP and ensures a local user row.
func (d *Directory) Authenticate(ctx context.Context, domain, username, password string) (*storage.User, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	domain = strings.ToLower(strings.TrimSpace(domain))
	if username == "" || password == "" || strings.Count(username, "@") != 1 {
		return nil, ErrInvalidCredentials
	}
	if domain == "" {
		if at := strings.LastIndex(username, "@"); at >= 0 {
			domain = username[at+1:]
		}
	}

	if !strings.HasSuffix(username, "@"+domain) {
		return nil, ErrInvalidCredentials
	}
	dc, ok := d.domainConfig(domain)
	if !ok || !dc.Enabled {
		return nil, ErrUnsupportedSource
	}

	if cached, hit := d.cache.get(username, password); hit {
		if !cached.ok {
			return nil, ErrInvalidCredentials
		}
		u, err := d.Store.GetUserByID(ctx, cached.userID)
		if err != nil {
			return nil, err
		}
		if u.AuthSource != "ldap" || !u.Enabled || !strings.EqualFold(u.Email, username) {
			return nil, ErrUserDisabled
		}
		state, err := d.Store.DirectoryState(ctx, u.ID)
		if err != nil {
			return nil, err
		}
		// A grant restored on another node cannot revalidate an old password.
		if state.Until > time.Now().UnixMilli() && cached.checked > state.Revoked {
			return u, nil
		}
	}

	checked := time.Now()
	entry, err := d.searchAndBind(ctx, dc, username, password)
	if err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			d.cache.setFail(username, password)
		} else if errors.Is(err, ErrUserDisabled) {
			return nil, ErrInvalidCredentials
		}
		return nil, err
	}

	u, err := d.ensureUser(ctx, domain, username, entry, dc)
	if err != nil {
		return nil, err
	}

	var groups []string
	mode := strings.ToLower(strings.TrimSpace(dc.Groups.Mode))
	if mode == "memberof" || mode == "search" {
		if g, gerr := d.resolveGroups(ctx, dc, entry); gerr == nil {
			groups = g
		}
	}
	u, err = d.applyRoles(ctx, u, dc, groups)
	if err != nil {
		return nil, err
	}

	if err = d.confirm(ctx, u.ID, checked, true); err != nil {
		return nil, err
	}
	d.cache.setOK(username, password, u.ID, checked)
	d.syncProfilePhoto(ctx, domain, u, entry)
	return u, nil
}

type ldapPerson struct {
	DN          string
	Email       string
	DisplayName string
	Groups      []string
	Photos      [][]byte
}

func (d *Directory) searchAndBind(ctx context.Context, dc config.LDAPDomainConfig, username, password string) (*ldapPerson, error) {
	attrs := append([]string{"dn", dc.AttrEmail, dc.AttrName}, ldapPhotoAttributes[:]...)
	if strings.EqualFold(dc.Groups.Mode, "memberof") {
		attr := dc.Groups.AttrMemberOf
		if attr == "" {
			attr = "memberOf"
		}
		attrs = append(attrs, attr)
	}

	filter := accessFilter(dc, username)
	req := ldap.NewSearchRequest(
		dc.BaseDN,
		ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 1, int(dc.Timeout.Seconds()), false,
		filter,
		append(attrs, statusAttributes...),
		nil,
	)
	conn, res, err := d.search(ctx, dc, req)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if len(res.Entries) != 1 || !directoryEntryActive(res.Entries[0]) {
		return nil, ErrUserDisabled
	}
	entry := res.Entries[0]

	// User bind to verify password.
	if err := conn.Bind(entry.DN, password); err != nil {
		return nil, ErrInvalidCredentials
	}

	email := strings.ToLower(entry.GetEqualFoldAttributeValue(dc.AttrEmail))
	if email == "" || !strings.EqualFold(email, username) {
		return nil, ErrInvalidCredentials
	}
	name := entry.GetAttributeValue(dc.AttrName)
	person := &ldapPerson{DN: entry.DN, Email: email, DisplayName: name, Photos: ldapProfilePhotos(entry)}
	if strings.EqualFold(dc.Groups.Mode, "memberof") {
		attr := dc.Groups.AttrMemberOf
		if attr == "" {
			attr = "memberOf"
		}
		for _, v := range entry.GetAttributeValues(attr) {
			v = strings.TrimSpace(v)
			if v != "" {
				person.Groups = append(person.Groups, v)
			}
		}
	}
	return person, nil
}

func dialEndpoint(dc config.LDAPDomainConfig) (*ldap.Conn, error) {
	u, err := url.Parse(dc.URL)
	if err != nil {
		return nil, err
	}
	timeout := dc.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	options := []ldap.DialOpt{ldap.DialWithDialer(&net.Dialer{Timeout: timeout})}
	var conn *ldap.Conn
	switch strings.ToLower(u.Scheme) {
	case "ldaps":
		conn, err = ldap.DialURL(dc.URL, append(options, ldap.DialWithTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}))...)
	default:
		conn, err = ldap.DialURL(dc.URL, options...)
	}
	if err != nil {
		return nil, err
	}
	conn.SetTimeout(timeout)
	if dc.StartTLS && strings.ToLower(u.Scheme) != "ldaps" {
		if err := conn.StartTLS(&tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}); err != nil {
			conn.Close()
			return nil, err
		}
	}

	return conn, nil
}

func (d *Directory) ensureUser(ctx context.Context, domain, username string, person *ldapPerson, dc config.LDAPDomainConfig) (*storage.User, error) {
	email := person.Email
	if email == "" {
		email = username
	}
	email = strings.ToLower(email)

	if !strings.HasSuffix(email, "@"+domain) {
		return nil, ErrInvalidCredentials
	}
	if existing, err := d.Store.GetUserByEmail(ctx, email); err == nil {
		if existing.AuthSource != "ldap" {
			return nil, ErrInvalidCredentials
		}
		if person.DisplayName != "" && person.DisplayName != existing.DisplayName {
			_ = d.Store.UpdateUserProfile(ctx, existing.ID, person.DisplayName)
			existing.DisplayName = person.DisplayName
		}
		if !existing.Enabled {
			return nil, ErrUserDisabled
		}
		return existing, nil
	} else if !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}

	dom, err := d.Store.GetDomainByName(ctx, domain)
	if err != nil {
		if !errors.Is(err, storage.ErrNotFound) {
			return nil, err
		}
		// Auto-create tenant/domain for JIT if missing.
		tenant, terr := d.Store.GetTenantByName(ctx, "default")
		if errors.Is(terr, storage.ErrNotFound) {
			tenant, terr = d.Store.CreateTenant(ctx, "default")
		}
		if terr != nil {
			return nil, terr
		}
		dom, err = d.Store.CreateDomain(ctx, tenant.ID, domain)
		if err != nil {
			return nil, err
		}
	}

	local := email
	if at := strings.LastIndex(email, "@"); at >= 0 {
		local = email[:at]
	}
	name := person.DisplayName
	if name == "" {
		name = local
	}
	u, err := d.Store.CreateUser(ctx, &storage.User{
		TenantID:     dom.TenantID,
		DomainID:     dom.ID,
		Email:        email,
		LocalPart:    local,
		DisplayName:  name,
		PasswordHash: "",
		AuthSource:   "ldap",
		Enabled:      true,
	})
	if err != nil {
		return nil, err
	}
	_ = dc
	return u, nil
}

// ExpandFilter replaces {email} and {user} placeholders in an LDAP filter.
func ExpandFilter(filter, email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	user := email
	if at := strings.LastIndex(email, "@"); at >= 0 {
		user = email[:at]
	}
	// Escape LDAP filter special chars in substitutions.
	escEmail := ldap.EscapeFilter(email)
	escUser := ldap.EscapeFilter(user)
	out := strings.ReplaceAll(filter, "{email}", escEmail)
	out = strings.ReplaceAll(out, "{user}", escUser)
	return out
}
