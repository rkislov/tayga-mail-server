package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func TestSIPDiagnosticsPermissions(t *testing.T) {
	ctx := t.Context()
	f := newFileFixture(t)
	user, err := f.s.store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.s.store.CreateTenant(ctx, "diagnostics-other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sipserver.Provision(ctx, f.s.store, user, "102"); err != nil {
		t.Fatal(err)
	}
	server, err := sipserver.Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", f.s.store, f.s.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	f.s.SetSIP(server)
	for index, role := range map[int]string{0: storage.RoleTenantAdmin, 1: storage.RoleSIPSupervisor, 2: storage.RoleGlobalAdmin} {
		if err := f.s.store.UpdateUserRoles(ctx, f.users[index], role); err != nil {
			t.Fatal(err)
		}
	}
	endpoint := func(tenantID string) string { return "/api/v1/admin/tenants/" + tenantID + "/sip/diagnostics" }
	local := endpoint(user.TenantID)
	foreign := endpoint(other.ID)
	f.call(-1, http.MethodGet, local, "", http.StatusUnauthorized)
	f.call(1, http.MethodGet, local, "", http.StatusForbidden)
	f.call(0, http.MethodGet, foreign, "", http.StatusForbidden)
	f.call(0, http.MethodPost, foreign+"/operator/check", "", http.StatusForbidden)
	f.call(0, http.MethodGet, local+"/operator/check", "", http.StatusMethodNotAllowed)
	f.call(0, http.MethodPost, local+"/operator/check", "", http.StatusNotFound)
	f.call(0, http.MethodGet, local+"?q="+strings.Repeat("x", 257), "", http.StatusBadRequest)
	w := f.call(0, http.MethodGet, local+"?q=102", "", http.StatusOK)
	var report sipserver.SIPDiagnostics
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if w.Header().Get("Cache-Control") != "no-store" || len(report.Phones) != 1 || report.Phones[0].Extension != "102" ||
		report.Phones[0].Registration != nil || len(report.Calls) != 0 {
		t.Fatalf("unexpected diagnostics response: %s", w.Body.String())
	}
	w = f.call(2, http.MethodGet, foreign, "", http.StatusOK)
	if !strings.Contains(w.Body.String(), `"phones":[]`) {
		t.Fatalf("phone leaked into another tenant: %s", w.Body.String())
	}
}
