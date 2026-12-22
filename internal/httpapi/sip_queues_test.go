package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func TestSIPQueueOverviewPermissions(t *testing.T) {
	ctx := t.Context()
	f := newFileFixture(t)
	st := f.s.store
	agent, err := st.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sipserver.Provision(ctx, st, agent, "102"); err != nil {
		t.Fatal(err)
	}
	sip, err := sipserver.Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", st, f.s.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sip.Close)
	f.s.SetSIP(sip)
	other, err := st.CreateTenant(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	for tenantID, extension := range map[string]string{agent.TenantID: "710", other.ID: "910"} {
		if _, err := sip.PutRouting(ctx, tenantID, sipserver.RoutingPlan{Voice: sipserver.VoiceConfig{Queues: []sipserver.VoiceQueue{
			{Extension: extension, Agents: []string{"102"}, WaitSeconds: 30, RequireJoin: true},
		}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.UpdateUserRoles(ctx, f.users[1], storage.RoleSIPSupervisor); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateUserRoles(ctx, f.users[2], storage.RoleGlobalAdmin); err != nil {
		t.Fatal(err)
	}

	const queues = "/api/v1/sip/queues"
	const overview = queues + "/overview"
	f.call(-1, http.MethodGet, overview, "", http.StatusUnauthorized)
	f.call(0, http.MethodGet, overview, "", http.StatusForbidden)
	f.call(1, http.MethodPut, overview, "", http.StatusMethodNotAllowed)
	f.call(1, http.MethodGet, overview+"?tenant_id="+other.ID, "", http.StatusForbidden)
	f.call(1, http.MethodGet, "/api/v1/admin/tenants/"+agent.TenantID+"/sip", "", http.StatusForbidden)
	f.call(0, http.MethodPut, queues, `{"extension":"710","paused":true}`, http.StatusConflict)
	f.call(0, http.MethodPut, queues, `{"extension":"710","paused":true,"joined":true}`, http.StatusBadRequest)
	f.call(0, http.MethodPut, queues, `{"extension":"710","joined":true}`, http.StatusOK)
	f.call(0, http.MethodPut, queues, `{"extension":"710","paused":true}`, http.StatusOK)

	load := func(user int, path, extension string) sipserver.SupervisorQueue {
		t.Helper()
		w := f.call(user, http.MethodGet, path, "", http.StatusOK)
		var result struct{ Queues []sipserver.SupervisorQueue }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Queues) != 1 || result.Queues[0].Extension != extension || len(result.Queues[0].Agents) != 1 {
			t.Fatalf("unexpected queue overview: %s", w.Body.String())
		}
		return result.Queues[0]
	}
	if got := load(1, overview, "710").Agents[0]; got.Name != agent.DisplayName || !got.Joined || !got.Paused {
		t.Fatalf("supervisor did not see assigned operator on pause: %+v", got)
	}
	if got := load(2, overview+"?tenant_id="+other.ID, "910").Agents[0]; got.Provisioned || got.Name != "" {
		t.Fatalf("operator leaked into another tenant: %+v", got)
	}

	const stats = queues + "/stats"
	const period = "?from=2026-06-02T00:00:00Z&to=2026-06-03T00:00:00Z"
	firstDay := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	save := func(tenantID, queue string, date time.Time, wait, talk int64, assigned map[string]storage.SIPQueueCallAgent) {
		t.Helper()
		if err := st.SaveSIPQueueCall(ctx, storage.SIPQueueCall{
			ID: storage.NewID(), TenantID: tenantID, Extension: queue, QueuedAtMS: date.UnixMilli(),
			Answered: talk > 0, WaitMS: wait, TalkMS: talk,
		}, assigned); err != nil {
			t.Fatal(err)
		}
	}
	answers := map[string]storage.SIPQueueCallAgent{agent.ID: {Extension: "102", Answered: true}}
	firstOffers := map[string]storage.SIPQueueCallAgent{
		agent.ID: {Extension: "102", Answered: true}, "historical-agent": {Extension: "105"},
	}
	save(agent.TenantID, "710", firstDay.Add(-time.Millisecond), 65000, 80000, answers)
	save(agent.TenantID, "710", firstDay, 1000, 5000, firstOffers)
	save(agent.TenantID, "710", firstDay.Add(3*time.Hour), 3000, 15000, answers)
	save(agent.TenantID, "799", firstDay.Add(5*time.Hour), 0, 0, nil)
	save(agent.TenantID, "710", firstDay.Add(24*time.Hour), 65000, 80000, answers)
	save(other.ID, "910", firstDay, 10000, 25000, nil)
	f.call(-1, http.MethodGet, stats+period, "", http.StatusUnauthorized)
	f.call(0, http.MethodGet, stats+period, "", http.StatusForbidden)
	f.call(1, http.MethodGet, stats+period+"&tenant_id="+other.ID, "", http.StatusForbidden)
	f.call(1, http.MethodGet, stats+"?from=2026-06-07T00:00:00Z&to=2026-06-03T00:00:00Z", "", http.StatusBadRequest)
	f.call(1, http.MethodGet, stats+"?from=invalid", "", http.StatusBadRequest)
	w := f.call(1, http.MethodGet, stats+period, "", http.StatusOK)
	var report storage.SIPQueueStats
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Queues) != 2 || len(report.Agents) != 2 {
		t.Fatalf("unexpected report scope: %s", w.Body.String())
	}
	answered := func(row storage.SIPQueueStatsRow, extension string) bool {
		return row.Extension == extension && row.Answered == 2 && row.Missed == 0 &&
			row.AverageWaitMS != nil && *row.AverageWaitMS == 2000 &&
			row.AverageTalkMS != nil && *row.AverageTalkMS == 10000
	}
	missed := func(row storage.SIPQueueStatsRow, extension string) bool {
		return row.Extension == extension && row.Answered == 0 && row.Missed == 1 && row.AverageWaitMS == nil && row.AverageTalkMS == nil
	}
	if !answered(report.Queues[0], "710") || !missed(report.Queues[1], "799") ||
		!answered(report.Agents[0], "102") || !missed(report.Agents[1], "105") {
		t.Fatalf("bad period, counts or averages: %s", w.Body.String())
	}

	const callbacks = "/api/v1/sip/queues/callbacks"
	const action = callbacks + "/action"
	f.call(-1, http.MethodPost, action, "{}", http.StatusUnauthorized)
	f.call(0, http.MethodPost, action, "{}", http.StatusForbidden)
	f.call(1, http.MethodGet, action, "", http.StatusMethodNotAllowed)
	f.call(1, http.MethodPost, action+"?tenant_id="+other.ID, "{}", http.StatusForbidden)
	f.call(1, http.MethodPost, action, `{"id":"x","action":"redial","number":"+74955556677"}`, http.StatusBadRequest)
	f.call(1, http.MethodPost, action, `{"id":"x","action":"cancel"}`, http.StatusNotFound)
	for tenantID, number := range map[string]string{agent.TenantID: "106", other.ID: "+74951230000"} {
		if err := st.SaveSIPQueueCallback(ctx, storage.SIPQueueCallback{
			ID: storage.NewID(), TenantID: tenantID, Extension: "710", Number: number, QueuedMS: firstDay.UnixMilli(), ExpiresMS: firstDay.Add(time.Hour).UnixMilli(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.call(-1, http.MethodGet, callbacks, "", http.StatusUnauthorized)
	f.call(0, http.MethodGet, callbacks, "", http.StatusForbidden)
	f.call(1, http.MethodPost, callbacks, "", http.StatusMethodNotAllowed)
	f.call(1, http.MethodGet, callbacks+"?tenant_id="+other.ID, "", http.StatusForbidden)
	for id, number := range map[int]string{1: "106", 2: "+74951230000"} {
		path := callbacks
		if id == 2 {
			path += "?tenant_id=" + other.ID
		}
		var result struct{ Callbacks []storage.SIPQueueCallback }
		w := f.call(id, http.MethodGet, path, "", http.StatusOK)
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Callbacks) != 1 || result.Callbacks[0].Number != number || result.Callbacks[0].Status != "waiting" {
			t.Fatalf("callbacks escaped scope or lacked status: %s", w.Body.String())
		}
	}

	plan, err := sip.GetRouting(ctx, agent.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	plan.Voice.Queues[0].Callback = &sipserver.QueueCallbackConfig{Digit: "1", MaxAttempts: 3, RetrySeconds: 10}
	if _, err = sip.PutRouting(ctx, agent.TenantID, plan); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	item := storage.SIPQueueCallback{ID: storage.NewID(), TenantID: agent.TenantID, Extension: "710", Number: "102", UserID: agent.ID, QueuedMS: now.UnixMilli(), ExpiresMS: now.Add(time.Minute).UnixMilli()}
	if err := st.SaveSIPQueueCallback(ctx, item); err != nil {
		t.Fatal(err)
	}
	original := storage.SIPQueueCall{ID: item.ID, TenantID: agent.TenantID, Extension: item.Extension, QueuedAtMS: item.QueuedMS}
	if err := st.EndSIPQueueCallback(ctx, original, nil, "waiting", "failed", "busy", now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	request := `{"id":"` + item.ID + `","action":"redial"}`
	f.call(1, http.MethodPost, action, request, http.StatusOK)
	f.call(1, http.MethodPost, action, request, http.StatusConflict)
	rows, err := st.ListSIPQueueCallbacks(ctx, agent.TenantID)
	if err != nil || len(rows) != 3 || rows[0].ParentID != item.ID {
		t.Fatalf("missing manual callback %v %v", rows, err)
	}
	cancel := `{"id":"` + rows[0].ID + `","action":"cancel"}`
	f.call(2, http.MethodPost, action+"?tenant_id="+other.ID, cancel, http.StatusNotFound)
	f.call(1, http.MethodPost, action, cancel, http.StatusOK)
	f.call(1, http.MethodPost, action, cancel, http.StatusConflict)
	if err := st.UpdateUserRoles(ctx, f.users[1], storage.RoleUser); err != nil {
		t.Fatal(err)
	}
	f.call(1, http.MethodGet, overview, "", http.StatusForbidden)
	f.call(1, http.MethodGet, stats+period, "", http.StatusForbidden)
	f.call(1, http.MethodPost, action, "{}", http.StatusForbidden)
}
