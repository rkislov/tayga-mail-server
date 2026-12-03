package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func (s *Server) handleSIPCallLog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	admin, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	tenantID, domainID := query.Get("tenant_id"), query.Get("domain_id")
	if tenantID == "" {
		tenantID = admin.TenantID
	}
	if domainID != "" {
		if !s.adminCanManageDomain(r, admin, domainID) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		domain, err := s.store.GetDomainByID(r.Context(), domainID)
		if errors.Is(err, storage.ErrNotFound) || (err == nil && domain.TenantID != tenantID) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "domain lookup failed"})
			return
		}
	} else if !s.canAdminTenantSIP(admin, tenantID) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	now := time.Now()
	since, until := now.AddDate(0, 0, -7), now
	var err error
	if raw := query.Get("from"); raw != "" {
		since, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid start time"})
			return
		}
	}
	if raw := query.Get("to"); raw != "" {
		until, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid end time"})
			return
		}
	}
	direction := query.Get("direction")
	search := strings.TrimSpace(query.Get("q"))
	page := 0
	if raw := query.Get("page"); raw != "" {
		page, err = strconv.Atoi(raw)
	}
	if err != nil || page < 0 || page > 10000 || len(search) > 256 || !until.After(since) ||
		until.Sub(since) > 32*24*time.Hour ||
		(direction != "" && direction != "inbound" && direction != "outbound" && direction != "internal") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid call log filters"})
		return
	}
	const pageSize = 50
	rows, err := s.store.ListSIPCallLog(r.Context(), storage.SIPCallLogFilter{
		TenantID: tenantID, DomainID: domainID, Direction: direction, Query: search,
		SinceMS: since.UnixMilli(), UntilMS: until.UnixMilli(), Limit: pageSize + 1, Offset: page * pageSize,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot load call log"})
		return
	}
	calls := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows[:min(pageSize, len(rows))] {
		calls = append(calls, json.RawMessage(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"calls": calls, "has_more": len(rows) > pageSize})
}
