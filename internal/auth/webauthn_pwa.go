// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"errors"
	"strings"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
)

const pwaPasskeySessionKind = "pwa_passkey"

// BeginPWAPasskey starts a passwordless ceremony with device verification.
// A password-plus-MFA challenge cannot be substituted for this ceremony.
func (s *WebAuthnService) BeginPWAPasskey(ctx context.Context, email string) (any, string, error) {
	if !s.Enabled() {
		return nil, "", ErrWebAuthnDisabled
	}
	user, err := s.Store.GetUserByEmail(ctx, strings.ToLower(strings.TrimSpace(email)))
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return nil, "", err
	}
	verify := webauthn.WithUserVerification(protocol.VerificationRequired)
	if pwaPasskeyLocalUser(user) {
		account, err := s.loadUser(ctx, user)
		if err != nil {
			return nil, "", err
		}
		if len(account.creds) > 0 {
			options, data, err := s.WA.BeginLogin(account, verify)
			if err != nil {
				return nil, "", err
			}
			id, err := s.saveSession(ctx, user.ID, pwaPasskeySessionKind, data)
			return options, id, err
		}
	}
	// Use a credential descriptor even when the account cannot use passkeys.
	// No verification state is created for the synthetic challenge.
	fake, err := randomToken(32)
	if err != nil {
		return nil, "", err
	}
	options, _, err := s.WA.BeginDiscoverableLogin(verify, webauthn.WithAllowedCredentials([]protocol.CredentialDescriptor{{
		Type: protocol.PublicKeyCredentialType, CredentialID: []byte(fake),
	}}))
	return options, uuid.NewString(), err
}

func (s *WebAuthnService) FinishPWAPasskey(ctx context.Context, sessionID string, credentialJSON []byte) (*TokenPair, string, error) {
	if !s.Enabled() {
		return nil, "", ErrWebAuthnDisabled
	}
	session, err := s.Store.GetWebAuthnSession(ctx, sessionID)
	if err != nil || session.Kind != pwaPasskeySessionKind {
		return nil, "", ErrWebAuthnSession
	}
	data, err := s.loadSession(ctx, sessionID, pwaPasskeySessionKind, session.UserID)
	if err != nil {
		return nil, "", err
	}
	user, err := s.Store.GetUserByID(ctx, session.UserID)
	if err != nil || !pwaPasskeyLocalUser(user) {
		return nil, "", ErrInvalidCredentials
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(credentialJSON)
	if err != nil {
		return nil, "", ErrInvalidCredentials
	}
	account, err := s.loadUser(ctx, user)
	if err != nil {
		return nil, "", err
	}
	credential, err := s.WA.ValidateLogin(account, *data, parsed)
	if err != nil {
		return nil, "", ErrInvalidCredentials
	}
	if err := s.persistCredentialUpdate(ctx, user.ID, credential); err != nil {
		return nil, "", err
	}
	pair, err := s.Tokens.IssueTokens(ctx, user.ID)
	return pair, user.Email, err
}

func pwaPasskeyLocalUser(user *storage.User) bool {
	return user != nil && user.Enabled && (user.AuthSource == "" || user.AuthSource == "local")
}
