package httpapi

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/tayga/tms/internal/storage"
)

type adminAccountRow struct {
	name, email, id string
	user            *storage.User
	resource        *storage.CalendarResource
}

func adminAccountMatches(name, email, search string) bool {
	return search == "" || strings.Contains(strings.ToLower(name+" "+email), search)
}

func (s *Server) writeAdminAccountsPage(w http.ResponseWriter, r *http.Request, admin *storage.User, users []*storage.User, domainID, tenantID, search string) {
	query := r.URL.Query()
	page, size := 1, 25
	for key, value := range map[string]*int{"page": &page, "page_size": &size} {
		if query.Has(key) {
			n, err := strconv.Atoi(query.Get(key))
			if err != nil || n < 1 || (key == "page_size" && n > 100) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid pagination"})
				return
			}
			*value = n
		}
	}

	var resources []*storage.CalendarResource
	var err error
	if domainID != "" {
		resources, err = s.store.ListCalendarResourcesByDomain(r.Context(), domainID, false)
	} else {
		if tenantID == "" {
			tenantID = admin.TenantID
		}
		resources, err = s.store.ListCalendarResourcesByTenant(r.Context(), tenantID, false)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	entries := make([]adminAccountRow, 0, len(users)+len(resources))
	for _, user := range users {
		name := user.DisplayName
		if name == "" {
			name = "—"
		}
		entries = append(entries, adminAccountRow{name: name, email: user.Email, id: user.ID, user: user})
	}
	for _, resource := range resources {
		if !adminAccountMatches(resource.DisplayName, resource.Email, search) || !s.adminCanManageDomain(r, admin, resource.DomainID) {
			continue
		}
		name := resource.DisplayName
		if name == "" {
			name = resource.LocalPart
		}
		entries = append(entries, adminAccountRow{name: name, email: resource.Email, id: "resource-" + resource.ID, resource: resource})
	}
	locale := language.Russian
	if query.Get("locale") == "en" {
		locale = language.English
	}
	names := collate.New(locale)
	slices.SortFunc(entries, func(a, b adminAccountRow) int {
		if result := names.CompareString(a.name, b.name); result != 0 {
			return result
		}
		if result := cmp.Compare(a.email, b.email); result != 0 {
			return result
		}
		return cmp.Compare(a.id, b.id)
	})

	total := len(entries)
	pages := max(1, (total+size-1)/size)
	page = min(page, pages)
	offset := (page - 1) * size
	outUsers := make([]map[string]any, 0, size)
	outResources := make([]map[string]any, 0, size)
	order := make([]string, 0, size)
	for _, entry := range entries[offset:min(offset+size, total)] {
		if entry.user != nil {
			outUsers = append(outUsers, s.adminUserJSON(r, entry.user))
		} else {
			outResources = append(outResources, resourceToJSON(entry.resource))
		}
		order = append(order, entry.id)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"users": outUsers, "resources": outResources, "order": order,
		"page": page, "page_size": size, "pages": pages, "total": total,
	})
}

func (s *Server) adminUserJSON(r *http.Request, u *storage.User) map[string]any {
	used, _ := s.store.SumMailboxBytes(r.Context(), u.ID)
	domainIDs, _ := s.store.ListDomainAdminDomains(r.Context(), u.ID)
	return map[string]any{
		"id":                u.ID,
		"email":             u.Email,
		"display_name":      u.DisplayName,
		"quota_bytes":       u.QuotaBytes,
		"used_bytes":        used,
		"enabled":           u.Enabled,
		"auth_source":       u.AuthSource,
		"roles":             storage.ParseRoles(u.Roles),
		"is_global_admin":   s.isGlobalAdminUser(u),
		"domain_ids":        domainIDs,
		"domain_id":         u.DomainID,
		"tenant_id":         u.TenantID,
		"service_class_id":  u.ServiceClassID,
		"migration_enabled": u.MigrationEnabled,
	}
}
