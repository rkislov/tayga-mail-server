package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func TestDomainSIPAdministrationAndPhonePackagePermissions(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	st := f.s.store
	owner, err := st.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	sip, err := sipserver.Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", st, f.s.log, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sip.Close)
	f.s.SetSIP(sip)
	other, err := st.CreateDomain(ctx, owner.TenantID, "other.test")
	if err != nil {
		t.Fatal(err)
	}
	for i, role := range map[int]string{1: storage.RoleDomainAdmin, 2: storage.RoleSIPSupervisor} {
		if err := st.UpdateUserRoles(ctx, f.users[i], role); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetDomainAdminDomains(ctx, f.users[1], []string{owner.DomainID}); err != nil {
		t.Fatal(err)
	}

	routing := "/api/v1/admin/domains/" + owner.DomainID + "/sip"
	provisioning := routing + "/provisioning"
	f.call(1, http.MethodGet, routing, "", http.StatusOK)
	f.call(0, http.MethodGet, provisioning, "", http.StatusForbidden)
	f.call(2, http.MethodGet, routing, "", http.StatusForbidden)
	f.call(1, http.MethodGet, "/api/v1/admin/domains/"+other.ID+"/sip", "", http.StatusForbidden)
	f.call(1, http.MethodGet, "/api/v1/admin/tenants/"+owner.TenantID+"/sip", "", http.StatusForbidden)
	const overview = "/api/v1/sip/queues/overview"
	f.call(0, http.MethodGet, overview, "", http.StatusForbidden)
	f.call(1, http.MethodGet, overview, "", http.StatusForbidden)
	f.call(2, http.MethodGet, overview, "", http.StatusOK)

	password, err := sipserver.Provision(ctx, st, owner, "101")
	if err != nil {
		t.Fatal(err)
	}
	request := sipserver.DomainProvisioningPlan{Enabled: true, AllowedNetworks: []string{"192.168.10.0/24"},
		Devices: []sipserver.PhoneAssignment{{MAC: "02:00:00:00:00:01", User: owner.Email, Profile: "yealink", Password: &password}},
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	w := f.call(1, http.MethodPut, provisioning, string(body), http.StatusOK)
	if bytes.Contains(w.Body.Bytes(), []byte(password)) {
		t.Fatal("administration response exposed a stored SIP password")
	}
	f.call(1, http.MethodPut, provisioning, string(body), http.StatusConflict)

	const packages = "/api/v1/sip/provisioning"
	const file = packages + "/020000000001"
	f.call(-1, http.MethodGet, file, "", http.StatusUnauthorized)
	f.call(1, http.MethodGet, file, "", http.StatusNotFound)
	f.call(2, http.MethodGet, file, "", http.StatusNotFound)
	w = f.call(0, http.MethodGet, file, "", http.StatusOK)
	if w.Header().Get("Content-Type") != "application/zip" || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("unsafe download headers: %v", w.Header())
	}
	if _, err := sipserver.Provision(ctx, st, owner, "101"); err != nil {
		t.Fatal(err)
	}
	f.call(0, http.MethodGet, file, "", http.StatusNotFound)

	now := time.Now().Add(-time.Minute).UnixMilli()
	for _, domainID := range []string{owner.DomainID, other.ID} {
		err := st.SaveSIPCallLog(ctx, storage.SIPCallLogRecord{
			TenantID: owner.TenantID, DomainID: domainID, StartedMS: now, Direction: "outbound",
			Search: "123%", Document: `{"call_id":"` + domainID + `","responses":[]}`,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	logPath := "/api/v1/admin/sip/calls?domain_id=" + owner.DomainID
	w = f.call(1, http.MethodGet, logPath+"&q=123%25", "", http.StatusOK)
	if !bytes.Contains(w.Body.Bytes(), []byte(owner.DomainID)) || bytes.Contains(w.Body.Bytes(), []byte(other.ID)) {
		t.Fatalf("domain call log escaped its scope: %s", w.Body)
	}
	f.call(1, http.MethodGet, "/api/v1/admin/sip/calls?domain_id="+other.ID, "", http.StatusForbidden)
	f.call(1, http.MethodGet, "/api/v1/admin/sip/calls", "", http.StatusForbidden)
}

func TestSIPHoldMusicAdminScopes(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	st := f.s.store
	owner, err := st.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	server, err := sipserver.Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", st, f.s.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	f.s.SetSIP(server)
	other, err := st.CreateDomain(ctx, owner.TenantID, "hold-music-other.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateUserRoles(ctx, f.users[0], storage.RoleTenantAdmin); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateUserRoles(ctx, f.users[1], storage.RoleDomainAdmin); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDomainAdminDomains(ctx, f.users[1], []string{owner.DomainID}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.PutRouting(ctx, owner.TenantID, sipserver.RoutingPlan{
		Voice: sipserver.VoiceConfig{Queues: []sipserver.VoiceQueue{{Extension: "710", Agents: []string{"101"}, WaitSeconds: 30}}},
	}); err != nil {
		t.Fatal(err)
	}
	readSettings := func(user int, path string) sipserver.HoldMusicView {
		t.Helper()
		var result sipserver.HoldMusicView
		if err := json.Unmarshal(f.call(user, http.MethodGet, path, "", http.StatusOK).Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	domain := "/api/v1/admin/domains/" + owner.DomainID + "/sip/hold-music"
	queue := "/api/v1/admin/tenants/" + owner.TenantID + "/sip/queue-music/710"
	f.call(1, http.MethodGet, queue, "", http.StatusForbidden)
	f.call(1, http.MethodGet, "/api/v1/admin/domains/"+other.ID+"/sip/hold-music/audio", "", http.StatusForbidden)
	f.call(2, http.MethodGet, domain, "", http.StatusForbidden)
	before := readSettings(1, domain)
	music := f.call(1, http.MethodGet, domain+"/audio?track=shore", "", http.StatusOK)
	if music.Header().Get("Content-Type") != "audio/wav" || music.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected preview headers: %v", music.Header())
	}
	upload := fmt.Sprintf("%s/audio?revision=%d", domain, before.Revision)
	f.call(1, http.MethodPut, upload, "invalid wave", http.StatusBadRequest, "Content-Type", "audio/wav")
	f.call(1, http.MethodPut, upload, music.Body.String(), http.StatusOK, "Content-Type", "audio/wav")
	after := readSettings(1, domain)
	if !after.HasCustom || after.Track != "custom" {
		t.Fatalf("domain did not save its custom track: %+v", after)
	}
	before = readSettings(0, queue)
	settings := fmt.Sprintf(`{"revision":%d,"track":"canopy","announce_wait":false}`, before.Revision)
	f.call(0, http.MethodPut, queue, settings, http.StatusOK)
	f.call(0, http.MethodPut, queue, settings, http.StatusConflict)
	after = readSettings(0, queue)
	if after.Track != "canopy" || after.AnnounceWait || after.HasCustom {
		t.Fatalf("queue did not save independent settings: %+v", after)
	}
}
