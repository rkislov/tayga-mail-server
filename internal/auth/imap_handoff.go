package auth

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/tayga/tms/internal/storage"
)

// Only the private IMAP worker registers this mechanism. No reusable access
// or refresh credential traverses the cluster after frontend Kerberos login.
const IMAPClusterMechanism = "X-TAYGA-GSS"
const handoffPrefix = "imap-gss:"

func (l *Layer) IMAPHandoff(ctx context.Context, u *storage.User) ([]byte, error) {
	if u == nil || !u.Enabled || u.AuthSource != "ldap" {
		return nil, ErrInvalidCredentials
	}
	state, err := l.Store.DirectoryState(ctx, u.ID)
	if err != nil || state.Until <= time.Now().UnixMilli() {
		return nil, ErrUserDisabled
	}
	token, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	claim := u.ID + "\n" + strconv.FormatInt(state.Revoked, 10)
	if err = l.Store.CreateOIDCState(ctx, handoffPrefix+token, claim, time.Now().Add(20*time.Second)); err != nil {
		return nil, err
	}
	return []byte(token), nil
}

type handoffSASL struct{ run func(string) error }

func (s *handoffSASL) Next(input []byte) ([]byte, bool, error) {
	if s.run == nil || len(input) != 43 {
		return nil, false, ErrInvalidCredentials
	}
	run := s.run
	s.run = nil
	if err := run(string(input)); err != nil {
		return nil, false, ErrInvalidCredentials
	}
	return nil, true, nil
}

func (l *Layer) IMAPHandoffServer(ctx context.Context, login func(*storage.User) error) sasl.Server {
	return &handoffSASL{run: func(token string) error {
		claim, err := l.Store.ConsumeOIDCState(ctx, handoffPrefix+token)
		id, revoked, ok := strings.Cut(claim, "\n")
		if err != nil || !ok {
			return ErrInvalidCredentials
		}
		u, err := l.Store.GetUserByID(ctx, id)
		if err != nil || !u.Enabled || u.AuthSource != "ldap" {
			return ErrInvalidCredentials
		}
		_, domain, _ := strings.Cut(u.Email, "@")
		if !l.dir.EnabledFor(domain) || l.Corporate[domain].Realm == "" {
			return ErrInvalidCredentials
		}
		state, err := l.Store.DirectoryState(ctx, id)
		if err != nil || state.Until <= time.Now().UnixMilli() || revoked != strconv.FormatInt(state.Revoked, 10) {
			return ErrUserDisabled
		}
		return login(u)
	}}
}
