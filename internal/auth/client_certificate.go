package auth

import (
	"context"
	"crypto/x509"
	"errors"
	"slices"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

// LoginWithVerifiedClientCertificate completes the web login after HTTPS has
// verified the certificate chain and the server has matched its enrolled digest.
func (l *Layer) LoginWithVerifiedClientCertificate(ctx context.Context, userID string, leaf *x509.Certificate) (*LoginResult, error) {
	if leaf == nil {
		return nil, ErrInvalidCredentials
	}
	u, err := l.Store.GetUserByID(ctx, userID)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if !u.Enabled || (u.AuthSource != "" && u.AuthSource != "local") ||
		!slices.ContainsFunc(leaf.EmailAddresses, func(address string) bool { return strings.EqualFold(u.Email, address) }) {
		return nil, ErrInvalidCredentials
	}

	return l.finishPrimaryLogin(ctx, u)
}
