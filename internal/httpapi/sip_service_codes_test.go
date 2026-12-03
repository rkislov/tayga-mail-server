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

func TestSIPServiceCodeSettingsAreScopedAndSurviveRoutingEdits(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	store := f.s.store
	admin, err := store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	for index, role := range []string{storage.RoleTenantAdmin, storage.RoleDomainAdmin} {
		if err := store.UpdateUserRoles(ctx, f.users[index], role); err != nil {
			t.Fatal(err)
		}
	}
	other, err := store.CreateTenant(ctx, "another SIP organization")
	if err != nil {
		t.Fatal(err)
	}
	sip, err := sipserver.Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", store, f.s.log, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sip.Close)
	f.s.SetSIP(sip)
	routing := "/api/v1/admin/tenants/" + admin.TenantID + "/sip"
	adminURL, userURL := routing+"/service-codes", "/api/v1/sip/service-codes"
	f.call(1, http.MethodGet, adminURL, "", http.StatusForbidden)
	f.call(0, http.MethodGet, "/api/v1/admin/tenants/"+other.ID+"/sip/service-codes", "", http.StatusForbidden)
	f.call(0, http.MethodPut, adminURL, `{"revision":0,"time":{"enabled":true,"code":"*81710","time_zone":"Europe/Moscow"}}`, http.StatusBadRequest)
	f.call(0, http.MethodPut, adminURL, `{"revision":0,"time":{"enabled":true,"code":"*200","time_zone":"Local"}}`, http.StatusBadRequest)
	f.call(0, http.MethodPut, adminURL, `{"revision":0,"time":{"enabled":true,"code":"*43","time_zone":"Europe/Moscow"}}`, http.StatusBadRequest)
	const valid = `{"revision":0,"time":{"enabled":true,"code":"*200","time_zone":"Asia/Yekaterinburg"}}`
	f.call(0, http.MethodPut, adminURL, valid, http.StatusOK)
	f.call(0, http.MethodPut, adminURL, valid, http.StatusConflict)

	agent, err := store.GetUserByID(ctx, f.users[1])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sipserver.Provision(ctx, store, agent, "123"); err != nil {
		t.Fatal(err)
	}
	plan := `{"revision":1,"voice":{"queues":[{"extension":"710","agents":["123"],"wait_seconds":30}]}}`
	f.call(0, http.MethodPut, routing, plan, http.StatusOK)

	for _, index := range []int{0, 1} {
		var result struct {
			sipserver.ServiceCodeSettings
			QueueExtensions []string `json:"queue_extensions"`
		}
		response := f.call(index, http.MethodGet, userURL, "", http.StatusOK)
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		wantCodes := []string{"*8", "*43", "*52", "*53", "*65", "*70", "*71", "*72", "*73", "*78", "*79", "*90", "*91", "*97"}
		if len(result.Services) != len(wantCodes) {
			t.Fatalf("unexpected built-in services: %+v", result.Services)
		}
		for i, code := range wantCodes {
			if result.Services[i].Code != code {
				t.Fatalf("unexpected built-in service %d: %+v", i, result.Services[i])
			}
		}
		if !result.Time.Enabled || result.Time.Code != "*200" || result.Time.TimeZone != "Asia/Yekaterinburg" || len(result.Queue) != 4 ||
			fmt.Sprint(result.QueueExtensions) != map[int]string{0: "[]", 1: "[710]"}[index] {
			t.Fatalf("unexpected code menu for account %d: %+v", index, result)
		}
	}
}
