package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/vks"
)

func TestGomonPilot(t *testing.T) {
	f := newFileFixture(t)
	owner, err := f.s.store.GetUserByID(t.Context(), f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: "tayga_sfu"}
	f.s.SetMeetings(&meetings.Service{})
	const path = "/api/v1/vks/meetings"
	const body = `{"gomon":true,"title":"Пилот","participants":["reader@example.com"]}`
	f.call(0, "POST", path, body, 403)
	var upstream, backup atomic.Int32
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { upstream.Add(1); w.WriteHeader(503) }))
	defer fail.Close()
	token := strings.Repeat("x", 32)
	t.Setenv("TAYGA_GOMON_TEST", token)
	var meeting vks.Meeting
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backup.Add(1)
		var m vks.Meeting
		if r.URL.Path != "/v1/integrations/tayga/meet" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+token ||
			json.NewDecoder(r.Body).Decode(&m) != nil || m.Room != meeting.Room || m.OwnerID != owner.ID || m.DomainID != owner.DomainID || m.TenantID != owner.TenantID || len(m.Participants) != 1 || m.Participants[0] != f.users[1] {
			t.Error("unexpected Gomon request")
			w.WriteHeader(400)
			return
		}
		w.Write([]byte(`{"code":"abc-defg-hjk"}`))
	}))
	defer api.Close()
	g := &f.s.cfg.VKS.Gomon
	*g = config.GomonConfig{AllowNew: true, TokenEnv: "TAYGA_GOMON_TEST", TenantID: owner.TenantID, DomainID: "other", PublicURL: "https://meet.example.test", APIOrigins: []string{fail.URL, api.URL}}
	f.call(0, "POST", path, body, 403)
	checkDefault := func(want bool) {
		t.Helper()
		var response struct {
			Default *bool `json:"gomon_default_for_web"`
		}
		if err := json.Unmarshal(f.call(0, "GET", path, "", 200).Body.Bytes(), &response); err != nil || response.Default == nil || *response.Default != want {
			t.Fatalf("Gomon web default, want %v", want)
		}
	}
	g.DefaultForWeb = true
	checkDefault(false)
	g.DomainID = owner.DomainID
	checkDefault(true)
	g.AllowNew = false
	checkDefault(false)
	g.AllowNew = true
	g.DefaultForWeb = false
	checkDefault(false)
	if !strings.Contains(f.call(0, "GET", path, "", 200).Body.String(), `"gomon_capacity":20`) {
		t.Fatal("pilot capacity")
	}
	invite := func(n int) string {
		users := make([]string, n)
		for i := range users {
			users[i] = f.users[1]
		}
		data, _ := json.Marshal(map[string]any{"title": "Limits", "participants": users, "gomon": true})
		return string(data)
	}
	f.call(0, "POST", path, invite(20), 400)
	g.Cascade = true
	if !strings.Contains(f.call(0, "GET", path, "", 200).Body.String(), `"gomon_capacity":500`) {
		t.Fatal("cascade capacity")
	}
	// Test the raw request limit. The store subsequently deduplicates addresses.
	f.call(0, "POST", path, invite(499), 201)
	f.call(0, "POST", path, invite(500), 400)
	g.Cascade = false
	f.call(0, "POST", path, `{"title":"Test","gomon":true,"webinar":true}`, 400)
	if !strings.Contains(f.call(0, "GET", path, "", 200).Body.String(), `"gomon_available":true`) {
		t.Fatal("pilot not visible")
	}
	regular := f.call(0, "POST", path, `{"title":"normal"}`, 201)
	if !strings.Contains(regular.Body.String(), `"tayga_sfu"`) {
		t.Fatal("default changed")
	}
	created := f.call(0, "POST", path, body, 201)
	if json.Unmarshal(created.Body.Bytes(), &meeting) != nil || meeting.Backend() != vks.ProviderGomon {
		t.Fatal(created.Body.String())
	}
	join := "/api/v1/vks/join/" + meeting.Room
	f.call(2, "POST", join, "", 404)
	if upstream.Load() != 0 || backup.Load() != 0 {
		t.Fatal("unauthorized request reached provider")
	}
	for _, i := range []int{0, 1} {
		resp := f.call(i, "POST", join, "", 200)
		if !strings.Contains(resp.Body.String(), "https://meet.example.test/abc-defg-hjk") || strings.Contains(resp.Body.String(), token) {
			t.Fatal("invalid join response")
		}
		g.AllowNew = false
	}
	f.call(0, "POST", path, body, 403)
	if !strings.Contains(f.call(0, "POST", path, `{"title":"native"}`, 201).Body.String(), `"tayga_sfu"`) {
		t.Fatal("native provider after pilot disabled")
	}
	g.APIOrigins = nil
	f.call(0, "POST", join, "", 404)
	if upstream.Load() != 2 || backup.Load() != 2 {
		t.Fatal("unexpected failover")
	}
}

func TestGomonNoRedirectOrPolicyBypass(t *testing.T) {
	for _, status := range []int{200, 302, 403, 409} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/integrations/tayga/meet" {
				t.Error("followed redirect")
			}
			w.Header().Set("Location", "/redirect")
			w.WriteHeader(status)
			w.Write([]byte(`{"code":"../admin"}`))
		}))
		t.Setenv("TAYGA_GOMON_TEST", strings.Repeat("x", 32))
		g := config.GomonConfig{TenantID: "t", DomainID: "d", TokenEnv: "TAYGA_GOMON_TEST", PublicURL: "https://meet.example.test", APIOrigins: []string{srv.URL, "http://127.0.0.1:1"}}
		link, got := resolveGomon(t.Context(), g, vks.Meeting{Provider: vks.ProviderGomon, TenantID: "t", DomainID: "d"})
		srv.Close()
		want := status
		if want == 200 || want == 302 {
			want = 502
		}
		if got != want || link != "" {
			t.Fatalf("status %d returned %d %q", status, got, link)
		}
	}
}

func TestGomonNativeRooms(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: "gomon"}
	f.s.SetMeetings(&meetings.Service{})
	const path = "/api/v1/vks/meetings"
	for _, body := range []string{`{"title":"Встреча","participants":["reader@example.com"]}`, `{"title":"Трансляция","webinar":true}`} {
		var m vks.Meeting
		if e := json.Unmarshal(f.call(0, "POST", path, body, 201).Body.Bytes(), &m); e != nil || m.Backend() != vks.ProviderSFU {
			t.Fatal("native signalling unavailable")
		}
		f.call(1, "POST", "/api/v1/vks/join/"+m.Room, "", 200)
		if !m.Webinar {
			f.call(2, "POST", "/api/v1/vks/join/"+m.Room, "", 404)
		}
	}
	if !strings.Contains(f.call(0, "GET", path, "", 200).Body.String(), `"media_transport":"gomon"`) {
		t.Fatal("wrong media transport")
	}
}
