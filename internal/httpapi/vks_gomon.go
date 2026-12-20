package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"hash/fnv"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/tayga/tms/internal/auth"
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
	return requestGomon(ctx, g, m, "", "", "")
}

var challengeFormat = regexp.MustCompile("^[A-Za-z0-9_-]{43}$")
var ticketFormat = regexp.MustCompile("^[0-9a-f]{64}$")

const gomonCheckPath = "/api/v1/vks/gomon/check"

func (s *Server) gomonJoin(r *http.Request, g config.GomonConfig, m vks.Meeting, uid string) (string, int) {
	challenge := r.Header.Get("X-Gomon-Challenge")
	if !g.SSO {
		if challenge != "" {
			return "", 403
		}
		return resolveGomon(r.Context(), g, m)
	}
	if m.ChannelID != "" || m.Webinar || !gomonScope(g, m.TenantID, m.DomainID) {
		return "", 403
	}
	// The Gomon tab starts the authorization flow and keeps its verifier locally.
	if challenge == "" {
		return g.PublicURL + "/tayga/" + m.Room, 200
	}
	if !challengeFormat.MatchString(challenge) {
		return "", 400
	}
	ot, err := s.store.GetOAuthTokenByAccess(r.Context(), auth.ParseBearerToken(r.Header.Get("Authorization")))
	if err != nil || ot.UserID != uid || ot.AndroidDeviceID.Valid || !ot.ExpiresAt.After(time.Now()) {
		return "", 403
	}
	return requestGomon(r.Context(), g, m, uid, ot.ID, challenge)
}

// A back-channel session check, only for the configured Gomon service.
func (s *Server) gomonCheck(w http.ResponseWriter, r *http.Request) {
	g := s.cfgLive().VKS.Gomon
	if !g.SSO || r.Method != http.MethodPost || !gomonScope(g, g.TenantID, g.DomainID) ||
		subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+os.Getenv(g.TokenEnv))) != 1 {
		http.NotFound(w, r)
		return
	}
	var in struct {
		User    string `json:"user_id"`
		Session string `json:"session_id"`
		Room    string `json:"room"`
	}
	if !decodeVKS(w, r, &in) {
		return
	}
	ctx := r.Context()
	active, err := s.store.OAuthSessionActive(ctx, in.Session, in.User)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if !active {
		w.WriteHeader(403)
		return
	}
	u, err := s.store.GetUserByID(ctx, in.User)
	if err != nil || !u.Enabled || u.TenantID != g.TenantID || u.DomainID != g.DomainID || u.AuthSource == "resource" || s.authn.CheckDirectory(ctx, u) != nil {
		w.WriteHeader(403)
		return
	}
	m, err := (vks.Meetings{Store: s.store}).Get(ctx, in.Room)
	if err != nil || m.Room != in.Room || m.ChannelID != "" || m.Webinar || s.vksMeetingProvider(ctx, m, u) != vks.ProviderGomon {
		w.WriteHeader(403)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func requestGomon(ctx context.Context, g config.GomonConfig, m vks.Meeting, uid, session, challenge string) (string, int) {
	if !gomonScope(g, m.TenantID, m.DomainID) || m.ChannelID != "" || m.Webinar || m.Backend() != vks.ProviderGomon {
		return "", http.StatusForbidden
	}
	path := "/v1/integrations/tayga/meet"
	payload := map[string]any{"tenant_id": m.TenantID, "domain_id": m.DomainID, "owner_id": m.OwnerID, "participants": m.Participants, "title": m.Title, "room": m.Room}
	if challenge != "" {
		path = "/v1/integrations/tayga/sso"
		payload["user_id"], payload["session_id"], payload["challenge"] = uid, session, challenge
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", http.StatusInternalServerError
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	// Spread concurrent authorizations over the shared replicas, keeping
	// a stable first choice for a user in a room. Retain the old order for
	// deployments that have not enabled SSO.
	first := 0
	if challenge != "" && len(g.APIOrigins) > 1 {
		h := fnv.New32a()
		_, _ = h.Write([]byte(m.Room + "\x00" + uid))
		first = int(h.Sum32() % uint32(len(g.APIOrigins)))
	}
	for i := range g.APIOrigins {
		origin := g.APIOrigins[(first+i)%len(g.APIOrigins)]
		if ctx.Err() != nil {
			break
		}
		attempt, stop := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(g.APIOrigins)-i))
		req, err := http.NewRequestWithContext(attempt, http.MethodPost, origin+path, bytes.NewReader(body))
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
			Code   string `json:"code"`
			Ticket string `json:"ticket"`
		}
		if len(raw) > 1024 || json.Unmarshal(raw, &out) != nil || !gomonCode.MatchString(out.Code) {
			return "", 502
		}
		if challenge != "" {
			if !ticketFormat.MatchString(out.Ticket) {
				return "", 502
			}
			return g.PublicURL + "/tayga/" + m.Room + "#ticket=" + out.Ticket, 200
		}
		return g.PublicURL + "/" + out.Code, 200
	}
	return "", 503
}
