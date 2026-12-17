// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tayga/tms/internal/gatewayctl"
)

func TestGatewayClaimsOnceAcrossCatalogRequests(t *testing.T) {
	f := newFileFixture(t)
	key := strings.Repeat("X", 52)
	rec := &gatewayRecord{Policy: gatewayctl.Policy{ID: "pbx", Name: "PBX", Enabled: true, Protocol: "sip", Revision: 1}, Digest: gatewayDigest(key),
		Calls: []gatewayctl.Call{{ID: "test", Created: time.Now(), State: "queued"}}}
	data, _ := json.Marshal(gatewayCatalog{"pbx": rec})
	if err := f.s.store.PutSetting(t.Context(), gatewayKey, string(data)); err != nil {
		t.Fatal(err)
	}
	syncAgent := func(secret string) (int, gatewayctl.Reply) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", gatewaySyncPath, bytes.NewBufferString("{\"id\":\"pbx\",\"revision\":1,\"status\":\"ready\"}"))
		r.Header.Set("Authorization", "Gateway "+secret)
		if !IsClusterMeetingCatalog(r) {
			t.Error("wrong cluster route")
		}
		f.s.meetingCatalog(w, r)
		var out gatewayctl.Reply
		if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
			t.Error(e)
		}
		return w.Code, out
	}
	if code, _ := syncAgent(strings.Repeat("Y", 52)); code != 401 {
		t.Fatal("accepted other key")
	}
	var wg sync.WaitGroup
	take := make(chan int, 8)
	for range 8 {
		wg.Go(func() {
			code, reply := syncAgent(key)
			if code != 200 {
				t.Errorf("status %d", code)
			}
			take <- len(reply.Start)
		})
	}
	wg.Wait()
	close(take)
	total := 0
	for n := range take {
		total += n
	}
	if total != 1 {
		t.Fatalf("dial command claimed %d times", total)
	}
	rec.Calls[0].State = "connected"
	rec.Calls[0].Updated = time.Now().Add(-time.Minute)
	data, _ = json.Marshal(gatewayCatalog{"pbx": rec})
	if err := f.s.store.PutSetting(t.Context(), gatewayKey, string(data)); err != nil {
		t.Fatal(err)
	}
	if code, _ := syncAgent(key); code != 200 {
		t.Fatal(code)
	}
	old, _, err := f.s.store.GetSetting(t.Context(), gatewayKey)
	if err != nil || !strings.Contains(old, "\"state\":\"failed\"") {
		t.Fatal("orphaned call still blocks line")
	}
}
