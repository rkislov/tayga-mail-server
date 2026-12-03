package mattermost

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"

	"github.com/tayga/tms/internal/storage"
)

var internalSIPNumber = regexp.MustCompile(`^[0-9]{2,8}$`)

func (s *API) EnableSIPCalls(enabled func() bool) { s.sipAvailable = enabled }

func (s *API) sipCallURL() (*url.URL, bool) {
	if s.sipAvailable == nil || !s.sipAvailable() {
		return nil, false
	}
	target, err := url.Parse(s.siteURL)
	if err != nil || target.Host == "" || (target.Scheme != "https" && target.Scheme != "http") {
		return nil, false
	}
	return target, true
}

func (s *API) sipCommandAvailable(r *http.Request, user *storage.User) bool {
	_, available := s.sipCallURL()
	if !available || !storage.ServiceAllowed(r.Context(), s.store, user, "sip") {
		return false
	}
	account, err := s.store.GetSIPExtension(r.Context(), user.ID)
	return err == nil && account.TenantID == user.TenantID
}

func (s *API) sipCommand(w http.ResponseWriter, r *http.Request, user *storage.User, fields []string) {
	target, available := s.sipCallURL()
	if !available || !s.sipCommandAvailable(r, user) {
		fail(w, 403, "tms.sip.unavailable", "SIP audio is unavailable")
		return
	}
	if len(fields) != 2 || fields[0] != "/call" || !internalSIPNumber.MatchString(fields[1]) {
		fail(w, 400, "tms.sip.invalid_command", "Use /call followed by an internal extension")
		return
	}
	line, err := s.store.FindSIPExtension(r.Context(), user.TenantID, fields[1])
	if err != nil {
		fail(w, 404, "tms.sip.extension_missing", "Extension not found")
		return
	}
	recipient, err := s.store.GetUserByID(r.Context(), line.UserID)
	if err != nil || !storage.ServiceAllowed(r.Context(), s.store, recipient, "sip") {
		fail(w, 404, "tms.sip.extension_missing", "Extension not found")
		return
	}
	query := target.Query()
	query.Set("sip_call", line.Number)
	target.RawQuery = query.Encode()
	target.Fragment = ""
	write(w, 200, map[string]string{"response_type": "ephemeral",
		"text": fmt.Sprintf("[Открыть SIP-звонок на %s](%s)", line.Number, target.String())})
}
