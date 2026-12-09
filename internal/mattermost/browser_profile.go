package mattermost

import (
	"encoding/json"
	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
	"net/http"
)

func (s *API) browserProfile(r *http.Request, u *storage.User) map[string]any {
	m := s.userModel(r.Context(), u, true)
	if locale, exists, err := s.store.GetSetting(r.Context(), "mattermost.locale:"+u.TenantID+":"+u.ID); err == nil && exists {
		m["locale"] = locale
	}
	return m
}
func (s *API) browserPatch(w http.ResponseWriter, r *http.Request, u *storage.User) {
	var patch map[string]json.RawMessage
	if !decode(w, r, &patch) {
		return
	}
	for key := range patch {
		if key != "locale" {
			s.unsupported(w, r)
			return
		}
	}
	var locale string
	if raw, ok := patch["locale"]; ok {
		if json.Unmarshal(raw, &locale) != nil || len(locale) > 20 || locale == "" {
			s.failure(w, chat.ErrInvalid)
			return
		}
		for _, c := range locale {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-') {
				s.failure(w, chat.ErrInvalid)
				return
			}
		}
		if err := s.store.PutSetting(r.Context(), "mattermost.locale:"+u.TenantID+":"+u.ID, locale); err != nil {
			s.failure(w, err)
			return
		}
	}
	write(w, 200, s.browserProfile(r, u))
}
