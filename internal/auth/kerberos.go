package auth

import (
	"context"
	"crypto/sha256"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

// Ticket verification, replay detection and message protection are delegated
// to the platform's MIT Kerberos GSS mechanism. No password is accepted here.
type securityContext interface {
	wrap([]byte) ([]byte, error)
	unwrap([]byte) ([]byte, error)
	close()
}

func kerberosEmail(principal, realm, domain string) (string, error) {
	user, issued, ok := strings.Cut(principal, "@")
	if !ok || realm == "" || realm != issued || user == "" || strings.ContainsAny(user, "/\\ \t\r\n\x00") || strings.HasSuffix(user, "$") {
		return "", ErrInvalidCredentials
	}
	return strings.ToLower(user) + "@" + domain, nil
}

func (l *Layer) NegotiateHTTP(ctx context.Context, p config.CorporateDomain, domain string, token []byte) (string, []byte, error) {
	sc, user, reply, err := acceptGSS(p, "HTTP", token)
	if err != nil {
		return "", nil, err
	}
	defer sc.close()
	email, err := kerberosEmail(user, p.Realm, domain)
	if err != nil || l.rememberTicket(ctx, token) != nil {
		return "", nil, ErrInvalidCredentials
	}
	return email, reply, nil
}

func (l *Layer) rememberTicket(ctx context.Context, token []byte) error {
	return l.Store.CreateOIDCState(ctx, "gss-replay:"+string(token), "kerberos", time.Now().Add(12*time.Minute))
}

func (l *Layer) HasKerberos() bool {
	if l == nil {
		return false
	}
	for _, p := range l.Corporate {
		if p.Realm != "" {
			return true
		}
	}
	return false
}

// RFC 4752 security-layer negotiation. Only offer no extra SASL layer over TLS.
type kerberosSASL struct {
	l             *Layer
	service       string
	tls           bool
	login         func(*storage.User) error
	mu            sync.Mutex
	sc            securityContext
	phase         int
	initial       [32]byte
	domain, email string
	timer         *time.Timer
}

func (l *Layer) NewGSSAPI(service string, tls bool, login func(*storage.User) error) sasl.Server {
	return &kerberosSASL{l: l, service: service, tls: tls, login: login}
}

func (s *kerberosSASL) clear() {
	if s.timer != nil {
		s.timer.Stop()
	}
	if s.sc != nil {
		s.sc.close()
		s.sc = nil
	}
	s.phase = 3
}

func (s *kerberosSASL) Next(input []byte) (out []byte, done bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		if err != nil || done {
			s.clear()
		}
	}()
	if !s.tls || len(input) > 256<<10 {
		return nil, false, ErrInvalidCredentials
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch s.phase {
	case 0:
		if input == nil {
			return []byte{}, false, nil
		}
		for domain, p := range s.l.Corporate {
			if p.Realm == "" {
				continue
			}
			sc, user, reply, e := acceptGSS(p, s.service, input)
			if e != nil {
				continue
			}
			s.sc = sc
			s.email, e = kerberosEmail(user, p.Realm, domain)
			if e != nil || s.l.rememberTicket(ctx, input) != nil {
				return nil, false, ErrInvalidCredentials
			}
			s.domain = domain
			s.timer = time.AfterFunc(45*time.Second, func() { s.mu.Lock(); defer s.mu.Unlock(); s.clear() })
			s.initial = sha256.Sum256(input)
			s.phase = 1
			if len(reply) > 0 {
				return reply, false, nil
			}
			input = nil
			break
		}
		if s.sc == nil {
			return nil, false, ErrInvalidCredentials
		}
		fallthrough
	case 1:
		// go-imap v1 passes the preceding buffer again for an empty SASL
		// response. Permit only that exact buffer on this established context.
		// The client must still sign its selection with this context's key.
		if len(input) != 0 && (s.service != "imap" || sha256.Sum256(input) != s.initial) {
			return nil, false, ErrInvalidCredentials
		}
		s.phase = 2
		offer, e := s.sc.wrap([]byte{1, 0, 0, 0})
		return offer, false, e
	case 2:
		selected, e := s.sc.unwrap(input)
		if e != nil || len(selected) < 4 || string(selected[:4]) != "\x01\x00\x00\x00" || (len(selected) > 4 && !strings.EqualFold(string(selected[4:]), s.email)) {
			return nil, false, ErrInvalidCredentials
		}
		u, e := s.l.protocolIdentity(ctx, s.domain, s.email)
		if e != nil {
			return nil, false, ErrInvalidCredentials
		}
		return nil, true, s.login(u)
	}
	return nil, false, ErrInvalidCredentials
}
