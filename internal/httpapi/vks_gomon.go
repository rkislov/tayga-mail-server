package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/vks"
)

func gomonScope(g config.GomonConfig, tenant, domain string) bool {
	token := os.Getenv(g.TokenEnv)
	return tenant != "" && domain != "" && tenant == g.TenantID && domain == g.DomainID && g.Validate() == nil && len(token) >= 32 && !strings.ContainsAny(token, " \r\n\t")
}

var gomonCode = regexp.MustCompile("^[a-z]{3}-[a-z]{4}-[a-z]{3}$")
var gomonClient = &http.Client{
	Timeout:       3 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// The API replicas must use one PostgreSQL database. Retrying the identical
// room binding after a lost response must never create a second conference.
func resolveGomon(ctx context.Context, g config.GomonConfig, m vks.Meeting) (string, int) {
	if !gomonScope(g, m.TenantID, m.DomainID) || m.ChannelID != "" || m.Webinar || m.Backend() != vks.ProviderGomon {
		return "", http.StatusForbidden
	}
	body, err := json.Marshal(map[string]any{"tenant_id": m.TenantID, "domain_id": m.DomainID, "owner_id": m.OwnerID, "participants": m.Participants, "title": m.Title, "room": m.Room})
	if err != nil {
		return "", http.StatusInternalServerError
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	for i, origin := range g.APIOrigins {
		if ctx.Err() != nil {
			break
		}
		attempt, stop := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(g.APIOrigins)-i))
		req, err := http.NewRequestWithContext(attempt, http.MethodPost, origin+"/v1/integrations/tayga/meet", bytes.NewReader(body))
		if err != nil {
			stop()
			return "", http.StatusServiceUnavailable
		}
		req.Header.Set("Authorization", "Bearer "+os.Getenv(g.TokenEnv))
		req.Header.Set("Content-Type", "application/json")
		res, err := gomonClient.Do(req)
		if err != nil {
			stop()
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(res.Body, 1025))
		res.Body.Close()
		stop()
		switch {
		case res.StatusCode >= 500:
			continue
		case res.StatusCode == 409:
			return "", 409
		case res.StatusCode == 403 || res.StatusCode == 400:
			return "", 403
		case res.StatusCode != 200:
			return "", 502
		case readErr != nil:
			continue
		}
		var out struct {
			Code string `json:"code"`
		}
		if len(raw) > 1024 || json.Unmarshal(raw, &out) != nil || !gomonCode.MatchString(out.Code) {
			return "", 502
		}
		return g.PublicURL + "/" + out.Code, 200
	}
	return "", 503
}
