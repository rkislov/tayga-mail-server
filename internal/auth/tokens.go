package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

var (
	ErrMFARequired    = errors.New("mfa required")
	ErrInvalidToken   = errors.New("invalid token")
	ErrTokenExpired   = errors.New("token expired")
	ErrInvalidMFACode = errors.New("invalid mfa code")
)

// TokenPair is issued after successful (password+MFA or OIDC) login.
type TokenPair struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
}

// LoginResult is returned by web login.
type LoginResult struct {
	Tokens      *TokenPair `json:"tokens,omitempty"`
	MFARequired bool       `json:"mfa_required"`
	Challenge   string     `json:"challenge,omitempty"`
	Methods     []string   `json:"methods,omitempty"` // totp, webauthn
	UserEmail   string     `json:"email,omitempty"`
}

// TokenService issues and validates opaque OAuth tokens for XOAUTH2/OAUTHBEARER.
type TokenService struct {
	dir   *Directory
	Store storage.Driver
	Cfg   config.MFAConfig
}

// IssueTokens creates a new access/refresh pair for userID.
func (t *TokenService) IssueTokens(ctx context.Context, userID string) (*TokenPair, error) {
	if err := t.checkID(ctx, userID); err != nil {
		return nil, err
	}
	next, err := t.newTokenPair(userID)
	if err != nil {
		return nil, err
	}
	if device := androidDeviceFromContext(ctx); device != nil {
		if device.UserID != userID {
			return nil, ErrInvalidCredentials
		}
		next.AndroidDeviceID = sql.NullString{String: device.ID, Valid: true}
	}
	_, err = t.Store.CreateOAuthToken(ctx, next)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	return &TokenPair{
		AccessToken:  next.AccessToken,
		RefreshToken: next.RefreshToken,
		TokenType:    "Bearer",
		ExpiresIn:    int(t.Cfg.AccessTokenTTL.Seconds()),
	}, nil
}

func (t *TokenService) newTokenPair(userID string) (*storage.OAuthToken, error) {
	access, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	refresh, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	return &storage.OAuthToken{UserID: userID, AccessToken: access, RefreshToken: refresh, ExpiresAt: now.Add(t.Cfg.AccessTokenTTL), RefreshExpiresAt: now.Add(t.Cfg.RefreshTokenTTL)}, nil
}

// ValidateAccessToken implements OIDCProvider for protocol auth.
func (t *TokenService) ValidateAccessToken(ctx context.Context, token string) (*storage.User, error) {
	if token == "" {
		return nil, ErrInvalidToken
	}
	ot, err := t.Store.GetOAuthTokenByAccess(ctx, token)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, ErrInvalidToken
		}
		return nil, err
	}
	if !TokenMatchesAndroidDevice(ctx, ot) {
		return nil, ErrInvalidToken
	}
	if time.Now().UTC().After(ot.ExpiresAt) {
		return nil, ErrTokenExpired
	}
	u, err := t.Store.GetUserByID(ctx, ot.UserID)
	if err != nil {
		return nil, err
	}
	if !u.Enabled {
		return nil, ErrUserDisabled
	}
	if err = t.dir.check(ctx, u, false); err != nil {
		return nil, err
	}
	return u, nil
}

// Refresh exchanges a refresh token for a new pair (rotating).
func (t *TokenService) Refresh(ctx context.Context, refreshToken string) (*TokenPair, error) {
	ot, err := t.Store.GetOAuthTokenByRefresh(ctx, refreshToken)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, ErrInvalidToken
		}
		return nil, err
	}
	if !TokenMatchesAndroidDevice(ctx, ot) {
		return nil, ErrInvalidToken
	}
	if time.Now().UTC().After(ot.RefreshExpiresAt) {
		return nil, ErrTokenExpired
	}
	if err := t.checkID(ctx, ot.UserID); err != nil {
		return nil, err
	}
	next, err := t.newTokenPair(ot.UserID)
	if err != nil {
		return nil, err
	}
	if err = t.Store.RotateOAuthToken(ctx, refreshToken, next); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, ErrInvalidToken
		}
		return nil, err
	}
	return &TokenPair{AccessToken: next.AccessToken, RefreshToken: next.RefreshToken, TokenType: "Bearer", ExpiresIn: int(t.Cfg.AccessTokenTTL.Seconds())}, nil
}

// RevokeAccess deletes the token row for the given access token.
func (t *TokenService) RevokeAccess(ctx context.Context, accessToken string) error {
	ot, err := t.Store.GetOAuthTokenByAccess(ctx, accessToken)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil
		}
		return err
	}
	return t.Store.DeleteOAuthToken(ctx, ot.ID)
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
