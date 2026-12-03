package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func TestSIPPickupGroupsRequireTenantAdminAndPreserveMembership(t *testing.T) {
	fixture := newFileFixture(t)
	store := fixture.s.store
	ctx := t.Context()
	admin, err := store.GetUserByID(ctx, fixture.users[0])
	if err != nil {
		t.Fatal(err)
	}
	for i, role := range []string{storage.RoleTenantAdmin, storage.RoleDomainAdmin} {
		user, err := store.GetUserByID(ctx, fixture.users[i])
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateUserRoles(ctx, user.ID, role); err != nil {
			t.Fatal(err)
		}
		if _, err := sipserver.Provision(ctx, store, user, []string{"101", "102"}[i]); err != nil {
			t.Fatal(err)
		}
	}
	other, err := store.CreateTenant(ctx, "another pickup organization")
	if err != nil {
		t.Fatal(err)
	}
	server, err := sipserver.Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", store, fixture.s.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	fixture.s.SetSIP(server)

	routing := "/api/v1/admin/tenants/" + admin.TenantID + "/sip"
	path := routing + "/pickup-groups"
	fixture.call(1, http.MethodGet, path, "", http.StatusForbidden)
	fixture.call(0, http.MethodGet, "/api/v1/admin/tenants/"+other.ID+"/sip/pickup-groups", "", http.StatusForbidden)
	payload := func(revision int, second string) string {
		return fmt.Sprintf(`{"revision":%d,"groups":[{"name":"Office","members":[%q,%q]}]}`, revision, fixture.users[0], second)
	}
	fixture.call(0, http.MethodPut, path, payload(0, other.ID), http.StatusBadRequest)
	fixture.call(0, http.MethodPut, path, payload(0, fixture.users[1]), http.StatusOK)
	fixture.call(0, http.MethodPut, path, payload(0, fixture.users[1]), http.StatusConflict)
	fixture.call(0, http.MethodPut, routing, `{"revision":1,"voice":{"voicemail":true}}`, http.StatusOK)

	var result sipserver.PickupGroupsView
	response := fixture.call(0, http.MethodGet, path, "", http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Revision != 2 || len(result.Groups) != 1 || len(result.Groups[0].Members) != 2 ||
		result.Groups[0].Members[1] != fixture.users[1] || len(result.Lines) != 2 {
		t.Fatalf("unexpected pickup settings %+v", result)
	}
}
