//go:build (!linux && !darwin) || (!amd64 && !arm64)

package auth

import "github.com/tayga/tms/internal/config"

func acceptGSS(config.CorporateDomain, string, []byte) (securityContext, string, []byte, error) {
	return nil, "", nil, ErrUnsupportedSource
}
