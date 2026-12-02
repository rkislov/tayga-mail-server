package httpapi

import (
	"errors"
	"net/http"

	"github.com/tayga/tms/internal/sipserver"
)

func (s *Server) handleSIPPhonebook(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	user := s.sipUser(w, r)
	if user == nil {
		return
	}
	format := r.URL.Query().Get("format")
	data, err := sipserver.ExportPhonebook(r.Context(), s.store, user.TenantID, format)
	if errors.Is(err, sipserver.ErrPhonebookFormat) {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "cannot export phonebook"})
		return
	}
	if format == "" || format == "vcard" {
		w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="tayga-phonebook.vcf"`)
	} else {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="tayga-phonebook.xml"`)
	}
	_, _ = w.Write(data)
}
