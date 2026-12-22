package sipserver

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/tayga/tms/internal/storage"
)

var ErrExtension = errors.New("extension must contain 2 to 8 digits")

const maxExtensionDigits = 8

func validExtension(number string) bool {
	if len(number) < 2 || len(number) > maxExtensionDigits {
		return false
	}
	for _, c := range number {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Provision replaces the previous device credential and returns the new secret once.
func Provision(ctx context.Context, store storage.Driver, user *storage.User, number string) (string, error) {
	if !validExtension(number) {
		return "", ErrExtension
	}
	var random [16]byte
	rand.Read(random[:])
	password := hex.EncodeToString(random[:])
	a1 := []byte(user.Email + ":" + realm + ":" + password)
	sha := sha256.Sum256(a1)
	legacy := md5.Sum(a1) // Interoperability with existing SIP Digest devices.
	err := store.SaveSIPExtension(ctx, user, &storage.SIPExtension{
		Number: number, CredentialID: storage.NewID(), DigestSHA256: hex.EncodeToString(sha[:]), DigestMD5: hex.EncodeToString(legacy[:]),
	})
	if err != nil {
		return "", err
	}
	return password, nil
}

func (s *Server) nonceMAC(req *sip.Request, prefix []byte) []byte {
	mac := hmac.New(sha256.New, s.key[:])
	mac.Write(prefix)
	mac.Write([]byte(req.Transport() + "\x00" + req.Source() + "\x00" + req.Method.String() + "\x00" + req.CallID().Value()))
	return mac.Sum(nil)
}

func (s *Server) challenge(req *sip.Request, tx sip.ServerTransaction, stale bool) {
	var prefix [16]byte
	binary.BigEndian.PutUint64(prefix[:8], uint64(time.Now().Unix()))
	rand.Read(prefix[8:])
	nonce := hex.EncodeToString(append(prefix[:], s.nonceMAC(req, prefix[:])...))
	var headers []sip.Header
	algorithms := []string{"SHA-256"}
	if !s.routing.bootstrap.Security.SHA256Only {
		algorithms = append(algorithms, "MD5")
	}
	for _, algorithm := range algorithms {
		chal := digest.Challenge{Realm: realm, Nonce: nonce, Algorithm: algorithm, QOP: []string{"auth"}, Stale: stale}
		headers = append(headers, sip.NewHeader("WWW-Authenticate", chal.String()))
	}
	respond(req, tx, 401, "Unauthorized", headers...)
}

func (s *Server) authorize(req *sip.Request, tx sip.ServerTransaction) (*storage.User, *storage.SIPExtension) {
	if !securePhone(req.Transport()) && (s.requireTLS || req.Recipient.IsEncrypted() || req.From().Address.IsEncrypted() || req.To().Address.IsEncrypted()) {
		respond(req, tx, 403, "TLS Required")
		return nil, nil
	}
	header := req.GetHeader("Authorization")
	if header == nil {
		s.challenge(req, tx, false)
		return nil, nil
	}
	cred, err := digest.ParseCredentials(header.Value())
	if err != nil || cred.Realm != realm || cred.URI != req.Recipient.String() || cred.QOP != "auth" || cred.Nc < 1 || cred.Cnonce == "" {
		respond(req, tx, 403, "Forbidden")
		return nil, nil
	}
	var nonce [16 + sha256.Size]byte
	n, err := hex.Decode(nonce[:], []byte(cred.Nonce))
	if len(cred.Nonce) != hex.EncodedLen(len(nonce)) || err != nil || n != len(nonce) || !hmac.Equal(nonce[16:], s.nonceMAC(req, nonce[:16])) {
		s.challenge(req, tx, true)
		return nil, nil
	}
	issued := time.Unix(int64(binary.BigEndian.Uint64(nonce[:8])), 0)
	expires := issued.Add(nonceLifetime)
	now := time.Now()
	if now.Before(issued) || !now.Before(expires) {
		s.challenge(req, tx, true)
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	user, err := s.store.GetUserByEmail(ctx, cred.Username)
	if err != nil || user == nil || !user.Enabled || user.AuthSource == "resource" || cred.Username != user.Email || !storage.ServiceAllowed(ctx, s.store, user, "sip") {
		respond(req, tx, 403, "Forbidden")
		return nil, nil
	}
	account, err := s.store.GetSIPExtension(ctx, user.ID)
	if err != nil || account.TenantID != user.TenantID {
		respond(req, tx, 403, "Forbidden")
		return nil, nil
	}
	var a1 string
	algorithm := strings.ToUpper(cred.Algorithm)
	switch algorithm {
	case "SHA-256":
		a1 = account.DigestSHA256
	case "MD5", "":
		if !s.routing.bootstrap.Security.SHA256Only {
			a1 = account.DigestMD5
		}
	}
	if a1 == "" {
		respond(req, tx, 403, "Forbidden")
		return nil, nil
	}
	expected, err := digest.Digest(&digest.Challenge{Realm: realm, Nonce: cred.Nonce, Algorithm: algorithm, QOP: []string{"auth"}}, digest.Options{
		Method: req.Method.String(), URI: cred.URI, Username: cred.Username, A1: a1, Cnonce: cred.Cnonce, Count: cred.Nc,
	})
	if err != nil || !hmac.Equal([]byte(expected.Response), []byte(cred.Response)) {
		respond(req, tx, 403, "Forbidden")
		return nil, nil
	}
	s.mu.Lock()
	_, reused := s.nonces[cred.Nonce]
	if !reused {
		s.nonces[cred.Nonce] = expires
	}
	s.mu.Unlock()
	if reused {
		s.challenge(req, tx, true)
		return nil, nil
	}
	if user.AuthSource == "ldap" && (s.directory == nil || (s.directory.CheckDirectory(ctx, user) != nil && s.directory.VerifyDirectory(ctx, user) != nil)) {
		respond(req, tx, 403, "Forbidden")
		return nil, nil
	}
	return user, account
}

func (s *Server) register(req *sip.Request, tx sip.ServerTransaction) {
	user, account := s.authorize(req, tx)
	if user == nil {
		return
	}
	line := s.officeLine(account)
	if line != nil && !line.allowsSource(req.Source()) {
		respond(req, tx, 403, "Forbidden")
		return
	}
	if req.To().Address.User != account.Number || req.From().Address.User != account.Number ||
		!s.localURI(req.Recipient, user) || !s.localURI(req.To().Address, user) || !s.localURI(req.From().Address, user) {
		respond(req, tx, 403, "Forbidden")
		return
	}
	contact := req.Contact()
	if len(req.GetHeaders("Contact")) > 1 {
		respond(req, tx, 400, "One Contact Required")
		return
	}
	if contact == nil {
		if reg, ok := s.lookupRegistration(account.CredentialID); ok {
			respond(req, tx, 200, "OK", reg.contactHeader())
			return
		}
		respond(req, tx, 200, "OK")
		return
	}
	if contact.Address.IsEncrypted() && !securePhone(req.Transport()) {
		respond(req, tx, 400, "SIPS Contact Requires TLS")
		return
	}
	expiry := defaultExpiry
	value, hasExpiry := contact.Params.Get("expires")
	if header := req.GetHeader("Expires"); header != nil && !hasExpiry {
		value, hasExpiry = header.Value(), true
	}
	if hasExpiry {
		var err error
		expiry, err = strconv.Atoi(value)
		if err != nil || expiry < 0 {
			respond(req, tx, 400, "Invalid Expiry")
			return
		}
		expiry = min(expiry, maximumExpiry)
	}
	if (contact.Address.Wildcard && expiry != 0) || (!contact.Address.Wildcard && contact.Address.Host == "") {
		respond(req, tx, 400, "Invalid Contact")
		return
	}
	if line != nil {
		line.mu.Lock()
		defer line.mu.Unlock()
	}
	now := time.Now()
	reg := registration{contact: *contact.Address.Clone(), source: req.Source(), transport: req.Transport(),
		callID: req.CallID().Value(), cseq: req.CSeq().SeqNo, refreshed: now, expires: now.Add(time.Duration(expiry) * time.Second)}
	s.mu.Lock()
	old, exists := s.registrations[account.CredentialID]
	if exists && old.callID == reg.callID && old.cseq >= reg.cseq {
		s.mu.Unlock()
		respond(req, tx, 500, "Out-of-order Registration")
		return
	}
	matches := exists && (contact.Address.Wildcard || old.contact.String() == reg.contact.String())
	if line != nil && (expiry > 0 || matches) {
		s.mu.Unlock()
		if expiry > 0 || s.webDestination(account) == nil {
			if err := line.bind(s, account.CredentialID, expiry); err != nil {
				if expiry > 0 {
					respond(req, tx, 503, "Registration Unavailable")
					return
				}
				s.log.Warn("SIP registrar release not confirmed", "line", account.Number)
			}
		}
		reg.refreshed = time.Now()
		reg.expires = reg.refreshed.Add(time.Duration(expiry) * time.Second)
		if b := line.current.Load(); expiry > 0 && b != nil && b.refresh.After(reg.expires) && s.webDestination(account) == nil {
			next := *b
			next.refresh = reg.expires
			line.current.Store(&next)
		}
		s.mu.Lock()
	}
	if expiry == 0 {
		if matches {
			s.forgetRegistration(old)
			delete(s.registrations, account.CredentialID)
		}
	} else {
		s.forgetRegistration(old)
		s.trackRegistration(user, account.CredentialID, &reg)
		s.registrations[account.CredentialID] = reg
	}
	s.mu.Unlock()
	if expiry == 0 {
		respond(req, tx, 200, "OK")
		return
	}
	respond(req, tx, 200, "OK", reg.contactHeader())
}

func (r registration) contactHeader() *sip.ContactHeader {
	remaining := max(1, int(time.Until(r.expires).Seconds()+0.999))
	params := sip.NewParams()
	params.Add("expires", strconv.Itoa(remaining))
	return &sip.ContactHeader{Address: r.contact, Params: params}
}

func (s *Server) lookupRegistration(id string) (registration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reg, exists := s.registrations[id]
	return reg, exists && time.Now().Before(reg.expires)
}
