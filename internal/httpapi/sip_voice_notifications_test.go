package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func TestSIPVoiceNotificationsAreScopedAndPreservedWithRouting(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	st := f.s.store
	owner, err := st.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	for i, role := range map[int]string{0: storage.RoleTenantAdmin, 1: storage.RoleDomainAdmin} {
		if err := st.UpdateUserRoles(ctx, f.users[i], role); err != nil {
			t.Fatal(err)
		}
	}
	other, err := st.CreateTenant(ctx, "another organization")
	if err != nil {
		t.Fatal(err)
	}
	server, err := sipserver.Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", st, f.s.log, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	f.s.SetSIP(server)
	tenantURL := "/api/v1/admin/tenants/" + owner.TenantID + "/sip"
	endpoint := tenantURL + "/notifications"
	f.call(1, http.MethodGet, endpoint, "", http.StatusForbidden)
	f.call(0, http.MethodGet, "/api/v1/admin/tenants/"+other.ID+"/sip/notifications", "", http.StatusForbidden)

	view := func(body []byte) sipserver.VoiceNotificationView {
		t.Helper()
		var result sipserver.VoiceNotificationView
		if err := json.Unmarshal(body, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	initial := view(f.call(0, http.MethodGet, endpoint, "", http.StatusOK).Body.Bytes())
	if initial.Language != "ru" || initial.Voice != "female" || len(initial.Prompts) != 10 {
		t.Fatalf("unexpected built-in voice profile: %+v", initial)
	}
	voices := map[string][]byte{}
	for _, lang := range []string{"ru", "en"} {
		for _, gender := range []string{"female", "male"} {
			path := endpoint + "/" + lang + "/voicemail?voice=" + gender
			recording := f.call(0, http.MethodGet, path, "", http.StatusOK)
			if recording.Header().Get("Content-Type") != "audio/wav" || !bytes.HasPrefix(recording.Body.Bytes(), []byte("RIFF")) {
				t.Fatal("no voice preview")
			}
			voices[lang+"/"+gender] = recording.Body.Bytes()
		}
		if bytes.Equal(voices[lang+"/female"], voices[lang+"/male"]) {
			t.Fatalf("two %s voices have identical audio", lang)
		}
	}
	custom := append([]byte(nil), voices["en/male"]...)
	custom[50] ^= 1
	ru := endpoint + "/ru/voicemail"
	f.call(0, http.MethodPut, ru, "junk", http.StatusBadRequest, "If-Match", "0")
	next := view(f.call(0, http.MethodPut, ru, string(custom), http.StatusOK, "If-Match", "0").Body.Bytes())
	if next.Revision != 1 || len(next.Custom["ru"]) != 1 {
		t.Fatalf("custom announcement was not installed: %+v", next)
	}
	if got := f.call(0, http.MethodGet, ru, "", http.StatusOK).Body.Bytes(); !bytes.Equal(got, custom) {
		t.Fatal("preview did not use the customized recording")
	}
	if got := f.call(0, http.MethodGet, ru+"?builtin=1", "", http.StatusOK).Body.Bytes(); !bytes.Equal(got, voices["ru/female"]) {
		t.Fatal("the stock version cannot be previewed")
	}
	f.call(0, http.MethodDelete, ru, "", http.StatusConflict, "If-Match", "0")
	next = view(f.call(0, http.MethodPut, endpoint, `{"revision":1,"language":"en","voice":"male"}`, http.StatusOK).Body.Bytes())
	if next.Language != "en" || next.Voice != "male" || len(next.Custom["ru"]) != 1 {
		t.Fatalf("changing language removed the custom recording: %+v", next)
	}
	en := endpoint + "/en/voicemail"
	if got := f.call(0, http.MethodGet, en, "", http.StatusOK).Body.Bytes(); !bytes.Equal(got, voices["en/male"]) {
		t.Fatal("a Russian custom announcement affected the English profile")
	}

	f.call(0, http.MethodPut, tenantURL, fmt.Sprintf(`{"revision":%d,"voice":{"voicemail":true}}`, next.Revision), http.StatusOK)
	still := view(f.call(0, http.MethodGet, endpoint, "", http.StatusOK).Body.Bytes())
	if still.Language != "en" || still.Voice != "male" || len(still.Custom["ru"]) != 1 {
		t.Fatal("routing edits replaced configured announcements")
	}
	f.call(0, http.MethodDelete, ru, "", http.StatusOK, "If-Match", fmt.Sprint(still.Revision))
	if got := f.call(0, http.MethodGet, ru+"?voice=female", "", http.StatusOK).Body.Bytes(); !bytes.Equal(got, voices["ru/female"]) {
		t.Fatal("restoring built-in audio failed")
	}
}
