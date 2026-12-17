package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

// Leave headroom for scheduling, replica failover and connection teardown.
const directoryLease = 10 * time.Minute
const refreshAhead = 6 * time.Minute

const computedControl = "msDS-User-Account-Control-Computed"

var statusAttributes = []string{"userAccountControl", computedControl, "nsAccountLock", "pwdAccountLockedTime", "lockoutTime"}

func directoryEntryActive(e *ldap.Entry) bool {
	if strings.EqualFold(e.GetEqualFoldAttributeValue("nsAccountLock"), "true") || e.GetEqualFoldAttributeValue("pwdAccountLockedTime") != "" {
		return false
	}
	for _, a := range []string{"userAccountControl", computedControl} {
		if raw := e.GetEqualFoldAttributeValue(a); raw != "" {
			n, err := strconv.ParseUint(raw, 10, 32)
			if err != nil || n&(2|16) != 0 {
				return false
			}
		}
	}
	// AD can retain lockoutTime after the lock expires. The computed flag takes precedence.
	if raw := e.GetEqualFoldAttributeValue("lockoutTime"); raw != "" && raw != "0" && e.GetEqualFoldAttributeValue(computedControl) == "" {
		return false
	}
	return true
}

func accessFilter(dc config.LDAPDomainConfig, email string) string {
	return ExpandFilter("(&"+dc.Filter+"("+dc.AttrEmail+"={email})"+dc.AccessFilter+")", email)
}

func (d *Directory) dial(ctx context.Context, dc config.LDAPDomainConfig) (*ldap.Conn, error) {
	c, _, e := d.search(ctx, dc, nil)
	return c, e
}

// Retry only transport and directory availability errors. Never retry a user's
// password, an empty search result or a definitive denial against another replica.
func (d *Directory) search(ctx context.Context, dc config.LDAPDomainConfig, req *ldap.SearchRequest) (*ldap.Conn, *ldap.SearchResult, error) {
	var last error
	for _, addr := range append([]string{dc.URL}, dc.BackupURLs...) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		dc.URL = addr
		if dc.Timeout <= 0 || dc.Timeout > 10*time.Second {
			dc.Timeout = 10 * time.Second
		}
		if deadline, ok := ctx.Deadline(); ok {
			dc.Timeout = min(dc.Timeout, time.Until(deadline))
			if dc.Timeout <= 0 {
				return nil, nil, context.DeadlineExceeded
			}
		}
		conn, err := dialEndpoint(dc)
		if err != nil {
			last = err
			continue
		}
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		if dc.BindDN != "" {
			err = conn.Bind(dc.BindDN, dc.BindPassword)
		}
		var res *ldap.SearchResult
		if err == nil && req != nil {
			res, err = conn.Search(req)
		}
		stop()
		if err == nil {
			return conn, res, nil
		}
		conn.Close()
		last = err
		if !ldap.IsErrorAnyOf(err, ldap.ErrorNetwork, ldap.LDAPResultBusy, ldap.LDAPResultUnavailable, ldap.LDAPResultTimeLimitExceeded, ldap.LDAPResultServerDown, ldap.LDAPResultTimeout) && !strings.Contains(err.Error(), "connection timed out") {
			break
		}
	}
	return nil, nil, fmt.Errorf("directory unavailable: %w", last)
}

func (d *Directory) active(ctx context.Context, dc config.LDAPDomainConfig, users []storage.DirectoryUser) (map[string]bool, error) {
	var filters strings.Builder
	filters.WriteString("(|")
	for _, u := range users {
		filters.WriteString(accessFilter(dc, u.Email))
	}
	filters.WriteByte(')')
	req := ldap.NewSearchRequest(dc.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, len(users)+1, 10, false, filters.String(), append([]string{dc.AttrEmail}, statusAttributes...), nil)
	c, res, err := d.search(ctx, dc, req)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	found := map[string]bool{}
	for _, e := range res.Entries {
		email := strings.ToLower(e.GetEqualFoldAttributeValue(dc.AttrEmail))
		_, duplicate := found[email]
		found[email] = !duplicate && directoryEntryActive(e)
	}
	return found, nil
}

func (d *Directory) confirm(ctx context.Context, id string, start time.Time, active bool) error {
	until := int64(0)
	if active {
		until = start.Add(directoryLease).UnixMilli()
	}
	v, err := d.Store.SaveDirectoryState(ctx, id, start.UnixMilli(), until)
	if err != nil {
		return err
	}
	if v.Until <= time.Now().UnixMilli() {
		return ErrUserDisabled
	}
	return nil
}

func (d *Directory) check(ctx context.Context, u *storage.User, fresh bool) error {
	if u == nil || !u.Enabled {
		return ErrUserDisabled
	}
	if u.AuthSource != "ldap" {
		return nil
	}
	if d == nil {
		return ErrUserDisabled
	}
	_, domain, _ := strings.Cut(strings.ToLower(u.Email), "@")
	dc, ok := d.domainConfig(domain)
	if !ok || !dc.Enabled {
		return ErrUserDisabled
	}
	now := time.Now()
	state, err := d.Store.DirectoryState(ctx, u.ID)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	if !fresh && err == nil {
		if state.Until <= now.UnixMilli() {
			return ErrUserDisabled
		}
		return nil
	}
	found, err := d.active(ctx, dc, []storage.DirectoryUser{{ID: u.ID, Email: u.Email}})
	if err != nil {
		return err
	}
	return d.confirm(ctx, u.ID, now, found[strings.ToLower(u.Email)])
}

func (l *Layer) CheckDirectory(ctx context.Context, u *storage.User) error {
	return l.dir.check(ctx, u, false)
}

// VerifyDirectory checks the directory after a separate service credential
// has been authenticated. A new login may restore a previously expired lease.
func (l *Layer) VerifyDirectory(ctx context.Context, u *storage.User) error {
	return l.dir.check(ctx, u, true)
}

func (t *TokenService) checkID(ctx context.Context, id string) error {
	if t.dir == nil {
		return nil
	}
	u, err := t.Store.GetUserByID(ctx, id)
	if err != nil {
		return err
	}
	return t.dir.check(ctx, u, false)
}

func (l *Layer) StartDirectoryWatch(ctx context.Context) {
	if l.dir == nil {
		return
	}
	// Reap independently of potentially slow LDAP connections. Every frontend
	// and backend observes revocations from the same SQL store.
	go watchEvery(ctx, 30*time.Second, l.closeRevoked)
	for domain, dc := range l.dir.Cfg.Domains {
		if dc.Enabled {
			go watchEvery(ctx, time.Minute, func(ctx context.Context) {
				if err := l.dir.refreshDomain(ctx, domain, dc); err != nil && ctx.Err() == nil {
					slog.Warn("directory refresh incomplete", "domain", domain)
				}
			})
		}
	}
}

func watchEvery(ctx context.Context, interval time.Duration, run func(context.Context)) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for ctx.Err() == nil {
		run(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (d *Directory) refreshDomain(ctx context.Context, domain string, dc config.LDAPDomainConfig) error {
	var cursor string
	for {
		users, err := d.Store.DirectoryDue(ctx, domain, time.Now().Add(refreshAhead).UnixMilli(), cursor, 64)
		if err != nil || len(users) == 0 {
			return err
		}
		started := time.Now()
		batch, cancel := context.WithTimeout(ctx, 45*time.Second)
		found, err := d.active(batch, dc, users)
		cancel()
		if err != nil {
			return err
		} // A directory outage never grants extra time.
		for _, u := range users {
			err = d.confirm(ctx, u.ID, started, found[strings.ToLower(u.Email)])
			if err != nil && !errors.Is(err, ErrUserDisabled) {
				return err
			}
			cursor = u.ID
		}
		if len(users) < 64 {
			return nil
		}
	}
}

func (l *Layer) closeRevoked(ctx context.Context) {
	type check struct {
		v   storage.DirectoryState
		err error
	}
	read, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	seen := map[string]check{}
	for _, entry := range l.Sessions() {
		if !entry.directory {
			continue
		}
		c, ok := seen[entry.UserID]
		if !ok {

			c.v, c.err = l.Store.DirectoryState(read, entry.UserID)
			seen[entry.UserID] = c
		}
		if c.err != nil || c.v.Until <= time.Now().UnixMilli() || entry.Started.UnixMilli() <= c.v.Revoked {
			l.disconnect(entry.ID)
		}
	}
	if err := l.Store.ExpireDirectoryStates(read); err != nil && ctx.Err() == nil {
		slog.Warn("directory expiry sweep incomplete")
	}
}

func (l *Layer) disconnect(id string) {
	l.sessions.mu.Lock()
	s, ok := l.sessions.items[id]
	var cancels []context.CancelFunc
	for _, cancel := range s.requests {
		cancels = append(cancels, cancel)
	}
	delete(l.sessions.items, id)
	l.sessions.mu.Unlock()
	if !ok {
		return
	}
	for _, cancel := range cancels {
		cancel()
	}
	if s.Connection && s.close != nil {
		go func() { _ = s.close() }()
	}
}
