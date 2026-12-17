package httpapi

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/crewjam/saml"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
)

const corporatePath = "/api/v1/auth/corporate/"
const samlBrowser = "__Host-tayga-saml"
const samlTicket = "__Host-tayga-sso"

func oneTimeID() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func setSSOCookie(w http.ResponseWriter, name, value string, seconds int) {
	same := http.SameSiteLaxMode
	if name == samlBrowser {
		same = http.SameSiteNoneMode
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: same, MaxAge: seconds})
}

func samlProvider(public, domain string, p config.CorporateDomain) (*saml.ServiceProvider, error) {
	base, err := url.Parse(public)
	if err != nil || base.Hostname() == "" || base.Scheme != "https" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || strings.Trim(base.Path, "/") != "" {
		return nil, errors.New("invalid public URL")
	}
	raw, err := os.ReadFile(p.SAMLMetadata)
	if err != nil {
		return nil, err
	}
	var idp saml.EntityDescriptor
	if xml.Unmarshal(raw, &idp) != nil || idp.EntityID == "" || len(idp.IDPSSODescriptors) == 0 || (!idp.ValidUntil.IsZero() && time.Now().After(idp.ValidUntil)) {
		return nil, errors.New("invalid IdP metadata")
	}
	meta, acs := *base, *base
	meta.Path = corporatePath + domain + "/metadata"
	acs.Path = corporatePath + domain + "/acs"
	sp := &saml.ServiceProvider{EntityID: meta.String(), MetadataURL: meta, AcsURL: acs, IDPMetadata: &idp, AuthnNameIDFormat: saml.EmailAddressNameIDFormat}
	dest, e := url.Parse(sp.GetSSOBindingLocation(saml.HTTPRedirectBinding))
	if e != nil || dest.Scheme != "https" || dest.Hostname() == "" || dest.User != nil {
		return nil, errors.New("invalid IdP login address")
	}
	return sp, nil
}

func samlIdentity(a *saml.Assertion, attribute string) string {
	if a == nil || a.Subject == nil || len(a.AuthnStatements) == 0 {
		return ""
	}
	if attribute == "" {
		if a.Subject.NameID == nil {
			return ""
		}
		return a.Subject.NameID.Value
	}
	var identity string
	for _, st := range a.AttributeStatements {
		for _, attr := range st.Attributes {
			if attr.Name != attribute {
				continue
			}
			if identity != "" || len(attr.Values) != 1 || attr.Values[0].Value == "" {
				return ""
			}
			identity = attr.Values[0].Value
		}
	}
	return identity
}

func (s *Server) handleCorporate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	path := strings.TrimPrefix(r.URL.Path, corporatePath)
	domain, action, _ := strings.Cut(path, "/")
	ctx := r.Context()
	if path == "enabled" && r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]bool{"enabled": len(s.cfg.Corporate) > 0})
		return
	}
	deny := func() {
		if s.siem != nil {
			s.siem.EmitAuth(false, "", requestIP(r), "corporate")
		}
		writeAuthError(w, auth.ErrInvalidCredentials)
	}
	if r.Method == http.MethodPost && action != "acs" && r.Header.Get("X-Tayga-SSO") != "1" {
		deny()
		return
	}
	if path == "exchange" && r.Method == http.MethodPost {
		c, e := r.Cookie(samlTicket)
		setSSOCookie(w, samlTicket, "", -1)
		if e != nil || len(c.Value) != 43 {
			deny()
			return
		}
		saved, e := s.store.ConsumeOIDCState(ctx, "sso-ticket:"+c.Value)
		if e != nil {
			deny()
			return
		}
		domain, email, ok := strings.Cut(saved, "\n")
		if !ok {
			deny()
			return
		}
		if s.cfg.Corporate[domain].SAMLMetadata == "" {
			deny()
			return
		}
		s.finishCorporate(w, r, domain, email)
		return
	}
	p, ok := s.cfg.Corporate[domain]
	if !ok || domain == "" {
		http.NotFound(w, r)
		return
	}
	if action == "options" && r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]bool{"saml": p.SAMLMetadata != "", "kerberos": p.Realm != ""})
		return
	}
	if action == "kerberos" && r.Method == http.MethodPost && p.Realm != "" {
		scheme, raw, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Negotiate") || raw == "" {
			w.Header().Set("WWW-Authenticate", "Negotiate")
			deny()
			return
		}
		if len(raw) > 256*1024 {
			deny()
			return
		}
		data, e := base64.StdEncoding.DecodeString(raw)
		if e != nil {
			deny()
			return
		}
		email, reply, e := s.authn.NegotiateHTTP(ctx, p, domain, data)
		if e != nil {
			deny()
			return
		}
		if len(reply) > 0 {
			w.Header().Set("WWW-Authenticate", "Negotiate "+base64.StdEncoding.EncodeToString(reply))
		}
		s.finishCorporate(w, r, domain, email)
		return
	}
	if p.SAMLMetadata == "" {
		http.NotFound(w, r)
		return
	}
	sp, e := samlProvider(s.cfg.HTTP.PublicURL, domain, p)
	if e != nil {
		http.Error(w, "SSO unavailable", 503)
		return
	}
	switch {
	case action == "metadata" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/samlmetadata+xml")
		_ = xml.NewEncoder(w).Encode(sp.Metadata())
	case action == "start" && r.Method == http.MethodPost:
		req, e := sp.MakeAuthenticationRequest(sp.GetSSOBindingLocation(saml.HTTPRedirectBinding), saml.HTTPRedirectBinding, saml.HTTPPostBinding)
		if e != nil {
			deny()
			return
		}
		state, browser := oneTimeID(), oneTimeID()
		dest, e := req.Redirect(state, sp)
		if e != nil || s.store.CreateOIDCState(ctx, "saml:"+domain+":"+state+":"+browser, req.ID, time.Now().Add(5*time.Minute)) != nil {
			deny()
			return
		}
		setSSOCookie(w, samlBrowser, browser, 300)
		writeJSON(w, 200, map[string]string{"location": dest.String()})
	case action == "acs" && r.Method == http.MethodPost:
		c, e := r.Cookie(samlBrowser)
		r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		if e != nil || len(c.Value) != 43 || r.URL.RawQuery != "" || r.ParseForm() != nil || len(r.PostForm["RelayState"]) != 1 || len(r.PostForm["SAMLResponse"]) != 1 || len(r.PostForm.Get("RelayState")) != 43 {
			deny()
			return
		}
		id, e := s.store.ConsumeOIDCState(ctx, "saml:"+domain+":"+r.PostForm.Get("RelayState")+":"+c.Value)
		if e != nil || id == "" {
			deny()
			return
		}
		setSSOCookie(w, samlBrowser, "", -1)
		raw, e := base64.StdEncoding.DecodeString(r.PostForm.Get("SAMLResponse"))
		if e != nil {
			deny()
			return
		}
		a, e := sp.ParseXMLResponse(raw, []string{id}, sp.AcsURL)
		if e != nil {
			deny()
			return
		}
		email := strings.ToLower(strings.TrimSpace(samlIdentity(a, p.SAMLIdentity)))
		if !strings.HasSuffix(email, "@"+domain) || strings.Count(email, "@") != 1 || strings.ContainsAny(email, "\r\n\x00") {
			deny()
			return
		}
		ticket := oneTimeID()
		if s.store.CreateOIDCState(ctx, "sso-ticket:"+ticket, domain+"\n"+email, time.Now().Add(time.Minute)) != nil {
			deny()
			return
		}
		setSSOCookie(w, samlTicket, ticket, 60)
		http.Redirect(w, r, "/#corporate", http.StatusSeeOther)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) finishCorporate(w http.ResponseWriter, r *http.Request, domain, email string) {
	result, e := s.authn.LoginWithCorporateIdentity(r.Context(), domain, email)
	if s.siem != nil {
		s.siem.EmitAuth(e == nil, email, requestIP(r), "corporate")
	}
	if e != nil {
		writeAuthError(w, auth.ErrInvalidCredentials)
		return
	}
	result.Tokens = s.pwaAuthTokens(w, r, result.Tokens)
	writeJSON(w, 200, result)
}
