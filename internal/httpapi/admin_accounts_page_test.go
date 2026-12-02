package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestAdminAccountsPagination(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	st := f.s.store
	admin, err := st.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateUserRoles(ctx, admin.ID, storage.RoleGlobalAdmin); err != nil {
		t.Fatal(err)
	}
	domain, err := st.CreateDomain(ctx, admin.TenantID, "pagination.example")
	if err != nil {
		t.Fatal(err)
	}
	users := make(map[string]string)
	for i, name := range []string{"Анна", "Зоя", "Борис"} {
		local := "person" + strconv.Itoa(i)
		user, err := st.CreateUser(ctx, &storage.User{
			TenantID: admin.TenantID, DomainID: domain.ID, Email: local + "@" + domain.Name,
			LocalPart: local, DisplayName: name, AuthSource: "local", Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		users[name] = user.ID
	}
	resource, err := st.CreateCalendarResource(ctx, &storage.CalendarResource{
		DomainID: domain.ID, LocalPart: "room", DisplayName: "Встреча", Kind: "room", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/admin/users?domain_id=" + url.QueryEscape(domain.ID)
	type pageResponse struct {
		Order              []string
		Users              []map[string]any
		Resources          []map[string]any
		Page, Total, Pages int
	}
	get := func(query string) pageResponse {
		t.Helper()
		w := f.call(0, http.MethodGet, base+query, "", http.StatusOK)
		var data pageResponse
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	first := get("&page=1&page_size=2")
	if first.Page != 1 || first.Total != 4 || first.Pages != 2 || !slices.Equal(first.Order, []string{users["Анна"], users["Борис"]}) {
		t.Fatalf("unexpected first page: %+v", first)
	}
	last := get("&page=200&page_size=2")
	if last.Page != 2 || len(last.Users) != 1 || len(last.Resources) != 1 ||
		!slices.Equal(last.Order, []string{"resource-" + resource.ID, users["Зоя"]}) {
		t.Fatalf("unexpected last page: %+v", last)
	}
	search := get("&page=2&page_size=2&q=" + url.QueryEscape("ВСТРЕЧА"))
	if search.Page != 1 || search.Total != 1 || !slices.Equal(search.Order, []string{"resource-" + resource.ID}) {
		t.Fatalf("unexpected search page: %+v", search)
	}
	empty := get("&page=5&page_size=2&q=missing")
	if empty.Page != 1 || empty.Pages != 1 || empty.Total != 0 || len(empty.Order) != 0 {
		t.Fatalf("unexpected empty page: %+v", empty)
	}
	legacy := get("")
	if len(legacy.Users) != 3 || legacy.Page != 0 || len(legacy.Resources) != 0 {
		t.Fatalf("unexpected legacy response: %+v", legacy)
	}
	f.call(0, http.MethodGet, base+"&page_size=101", "", http.StatusBadRequest)
	f.call(1, http.MethodGet, base+"&page=1", "", http.StatusForbidden)
}
