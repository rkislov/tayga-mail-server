package mattermost

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Browser sessions use the existing revocable TMS token, scoped to the chat UI.
func sessionToken(r *http.Request) string {
	if token := bearer(r); token != "" {
		return token
	}
	cookie, err := r.Cookie("MMAUTHTOKEN")
	if err != nil {
		return ""
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		csrf, err := r.Cookie("MMCSRF")
		if err != nil || csrf.Value == "" || subtle.ConstantTimeCompare([]byte(csrf.Value), []byte(r.Header.Get("X-CSRF-Token"))) != 1 {
			return ""
		}
	}
	return cookie.Value
}
func sameOrigin(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		return err == nil && strings.EqualFold(u.Host, r.Host)
	}
	return true
}
func browserCookies(w http.ResponseWriter, r *http.Request, token, userID string, expires time.Time) {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	maxAge := 0
	csrf := hex.EncodeToString(raw)
	if token == "" {
		maxAge = -1
		csrf = ""
	} else {
		maxAge = max(1, int(time.Until(expires).Seconds()))
	}
	for name, value := range map[string]string{"MMAUTHTOKEN": token, "MMCSRF": csrf, "MMUSERID": userID} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/mattermost", HttpOnly: name == "MMAUTHTOKEN", Secure: r.TLS != nil || strings.HasPrefix(r.Header.Get("Origin"), "https://"), SameSite: http.SameSiteLaxMode, MaxAge: maxAge, Expires: expires})
	}
}
