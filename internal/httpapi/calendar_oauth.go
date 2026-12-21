// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

const calendarOAuthPath = "/api/v1/calendar/oauth/"
const graphBase = "https://graph.microsoft.com/v1.0"

var errCalendarLogin = errors.New("Войдите в календарь через OAuth 2.0 ещё раз")

// Temporary, single-browser authorization. Neither token is returned to JS.
type calendarFlow struct {
	User, Provider, Verifier, Browser, Binding string
	Until                                      time.Time
	Started, Failed                            bool
	Token                                      *oauth2.Token
}
type calendarOAuthFlows struct {
	mu      sync.Mutex
	pending map[string]calendarFlow
}
type calendarProvider struct {
	cfg                oauth2.Config
	kind, api, binding string
}

func secureEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == "" && u.RawQuery == ""
}
func (s *Server) calendarProvider(name string) (calendarProvider, error) {
	var p calendarProvider
	v, ok := s.cfg.CalendarOAuth[name]
	if !ok || name == "" || v.ClientID == "" || !secureEndpoint(s.cfg.HTTP.PublicURL) {
		return p, errCalendarLogin
	}
	p.kind = v.Kind
	p.api = v.URL
	switch p.kind {
	case "graph", "exchange":
		if v.Tenant == "" {
			v.Tenant = "organizations"
		}
		if strings.ContainsAny(v.Tenant, "/?#\\") || v.Tenant == "." || v.Tenant == ".." {
			return p, errCalendarLogin
		}
		base := "https://login.microsoftonline.com/" + url.PathEscape(v.Tenant) + "/oauth2/v2.0/"
		if v.AuthorizeURL == "" {
			v.AuthorizeURL = base + "authorize"
		}
		if v.TokenURL == "" {
			v.TokenURL = base + "token"
		}
		if p.kind == "graph" {
			p.api = graphBase
			if len(v.Scopes) == 0 {
				v.Scopes = []string{"offline_access", "https://graph.microsoft.com/Calendars.ReadWrite"}
			}
		} else {
			if p.api == "" {
				p.api = "https://outlook.office365.com/EWS/Exchange.asmx"
			}
			if len(v.Scopes) == 0 {
				v.Scopes = []string{"offline_access", "https://outlook.office365.com/EWS.AccessAsUser.All"}
			}
		}
	case "caldav":
		if len(v.Scopes) == 0 {
			return p, errCalendarLogin
		}
	default:
		return p, errCalendarLogin
	}
	if !secureEndpoint(p.api) || !secureEndpoint(v.AuthorizeURL) || !secureEndpoint(v.TokenURL) {
		return p, errCalendarLogin
	}
	src := calendarSource{URL: p.api, Kind: p.kind, Auth: "oauth2", Provider: name}
	if validateCalendarSource(&src) != nil {
		return p, errCalendarLogin
	}
	p.api = src.URL
	secret := ""
	if v.ClientSecretEnv != "" {
		secret = os.Getenv(v.ClientSecretEnv)
		if secret == "" {
			return p, errCalendarLogin
		}
	}
	p.cfg = oauth2.Config{ClientID: v.ClientID, ClientSecret: secret, Scopes: v.Scopes, RedirectURL: strings.TrimRight(s.cfg.HTTP.PublicURL, "/") + calendarOAuthPath + "callback",
		Endpoint: oauth2.Endpoint{AuthURL: v.AuthorizeURL, TokenURL: v.TokenURL, AuthStyle: oauth2.AuthStyleInParams}}
	config, _ := json.Marshal(v)
	fingerprint := sha256.Sum256(config)
	p.binding = base64.RawURLEncoding.EncodeToString(fingerprint[:])
	return p, nil
}
func (s *Server) calendarProviders() map[string]string {
	out := map[string]string{}
	for name := range s.cfg.CalendarOAuth {
		if p, err := s.calendarProvider(name); err == nil {
			out[name] = p.kind
		}
	}
	return out
}

func (s *Server) handleCalendarOAuth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	action := strings.TrimPrefix(r.URL.Path, calendarOAuthPath)
	flows := &s.calendarFlows
	if action == "callback" && r.Method == http.MethodGet {
		state := r.URL.Query().Get("state")
		cookie, err := r.Cookie("__Host-calendar-" + state)
		flows.mu.Lock()
		flow, ok := flows.pending[state]
		if !ok || flow.Started || flow.Until.Before(time.Now()) || err != nil || cookie.Value != flow.Browser {
			flows.mu.Unlock()
			http.Error(w, "Недействительный запрос входа", 400)
			return
		}
		flow.Started = true
		flows.pending[state] = flow
		flows.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: cookie.Name, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		p, err := s.calendarProvider(flow.Provider)
		code := r.URL.Query().Get("code")
		if err == nil && p.binding == flow.Binding && code != "" && r.URL.Query().Get("error") == "" {
			client := s.newCalendarClient(calendarSource{})
			defer client.CloseIdleConnections()
			ctx := context.WithValue(r.Context(), oauth2.HTTPClient, client)
			flow.Token, err = p.cfg.Exchange(ctx, code, oauth2.VerifierOption(flow.Verifier))
		}
		flow.Failed = err != nil || !flow.Token.Valid() || !strings.EqualFold(flow.Token.Type(), "Bearer")
		flow.Verifier, flow.Browser = "", ""
		flows.mu.Lock()
		if _, ok := flows.pending[state]; ok {
			flows.pending[state] = flow
		}
		flows.mu.Unlock()
		if flow.Failed {
			http.Error(w, "Не удалось войти. Закройте вкладку и повторите вход.", 400)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("Вход выполнен. Закройте эту вкладку и вернитесь в «Тайгу»."))
		return
	}
	au, err := s.userFromBearer(r)
	if err != nil {
		w.WriteHeader(401)
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	var input struct{ Provider, Flow string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input) != nil {
		w.WriteHeader(400)
		return
	}
	flows.mu.Lock()
	defer flows.mu.Unlock()
	if flows.pending == nil {
		flows.pending = map[string]calendarFlow{}
	}
	for id, f := range flows.pending {
		if time.Now().After(f.Until) {
			delete(flows.pending, id)
		}
	}
	switch action {
	case "start":
		p, err := s.calendarProvider(input.Provider)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		if len(flows.pending) >= 512 {
			w.WriteHeader(429)
			return
		}
		id := rand.Text()
		f := calendarFlow{User: au.ID, Provider: input.Provider, Binding: p.binding, Verifier: oauth2.GenerateVerifier(), Browser: rand.Text(), Until: time.Now().Add(10 * time.Minute)}
		flows.pending[id] = f
		time.AfterFunc(time.Until(f.Until), func() { flows.mu.Lock(); delete(flows.pending, id); flows.mu.Unlock() })
		http.SetCookie(w, &http.Cookie{Name: "__Host-calendar-" + id, Value: f.Browser, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
		writeJSON(w, 200, map[string]string{"flow": id, "url": p.cfg.AuthCodeURL(id, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(f.Verifier))})
	case "status":
		f, ok := flows.pending[input.Flow]
		if !ok || f.User != au.ID {
			w.WriteHeader(404)
			return
		}
		writeJSON(w, 200, map[string]bool{"ready": f.Token != nil && !f.Failed, "failed": f.Failed})
	default:
		w.WriteHeader(404)
	}
}

func (s *Server) grantCalendar(user, id string, src calendarSource, consume bool) (calendarConnection, error) {
	p, err := s.calendarProvider(src.Provider)
	if err != nil || src.Kind != p.kind {
		return calendarConnection{}, errCalendarLogin
	}
	flows := &s.calendarFlows
	flows.mu.Lock()
	defer flows.mu.Unlock()
	f, ok := flows.pending[id]
	if !ok || f.Failed || f.Provider != src.Provider || f.Binding != p.binding || f.User != user || f.Until.Before(time.Now()) || !f.Token.Valid() {
		return calendarConnection{}, errCalendarLogin
	}
	if consume {
		delete(flows.pending, id)
	}
	c := calendarConnection{calendarSource: calendarSource{URL: p.api, Provider: src.Provider, Kind: p.kind, Collection: src.Collection, Auth: "oauth2"}, Token: f.Token, Binding: p.binding}
	c.bearer = f.Token.AccessToken
	return c, nil
}

func (s *Server) refreshCalendarGrant(ctx context.Context, c *calendarConnection, client *http.Client) error {
	if c.Auth != "oauth2" {
		return nil
	}
	p, err := s.calendarProvider(c.Provider)
	if err != nil || p.binding != c.Binding || p.kind != c.Kind || p.api != c.URL || c.Token == nil {
		return errCalendarLogin
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, client)
	token, err := p.cfg.TokenSource(ctx, c.Token).Token()
	if err != nil || !token.Valid() || !strings.EqualFold(token.Type(), "Bearer") {
		return errCalendarLogin
	}
	c.Token = token
	c.bearer = token.AccessToken
	return nil
}
