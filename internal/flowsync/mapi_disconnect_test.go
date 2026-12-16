// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestWaitingNotificationAfterClientDisconnect(t *testing.T) {
	user := &storage.User{ID: "owner", TenantID: "tenant"}
	session := &mapiSession{user: user.ID, tenant: user.TenantID, endpoint: mapiMailboxPath, sequence: "sequence", expires: time.Now().Add(time.Hour)}
	h := &mapiHTTP{sessions: map[string]*mapiSession{"ctx": session}}
	request := func(trace *requestTrace) *http.Request {
		r := httptest.NewRequestWithContext(context.WithValue(t.Context(), traceKey{}, trace), "POST", mapiMailboxPath, nil)
		r.AddCookie(&http.Cookie{Name: mapiContextCookie, Value: "ctx"})
		r.AddCookie(&http.Cookie{Name: mapiSequenceCookie, Value: "sequence"})
		return r
	}
	trace := &requestTrace{Command: "NotificationWait"}
	w := httptest.NewRecorder()
	ctx, cancel := context.WithTimeout(request(trace).Context(), 5*time.Second)
	defer cancel()
	req := request(trace).WithContext(ctx)
	done := make(chan struct{})
	go func() { defer close(done); h.waitForNotification(w, req, user, make([]byte, 8), time.Now()) }()
	for {
		h.mu.Lock()
		waiting := session.waitCancel != nil
		h.mu.Unlock()
		if waiting {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("no pending wait")
		}
		time.Sleep(time.Millisecond)
	}
	if _, code := h.advance(httptest.NewRecorder(), request(&requestTrace{}), user, mapiMailboxPath, "Disconnect", true, false, time.Now()); code != 0 {
		t.Fatal(code)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Disconnect did not wake NotificationWait")
	}
	event, synced := diagnosticResult(trace, "mapi-http", w.Code)
	if w.Header().Get("X-ResponseCode") != "10" || trace.Result != "mapi_status_10" || event.Code != "" || !event.WaitDisconnected || synced {
		t.Fatalf("disconnect diagnostic or wire status: %+v", event)
	}
	// A new call on that same cookie still reports a real error.
	stale := &requestTrace{Command: "NotificationWait"}
	recorder := httptest.NewRecorder()
	h.waitForNotification(recorder, request(stale), user, make([]byte, 8), time.Now())
	event, synced = diagnosticResult(stale, "mapi-http", recorder.Code)
	if event.Code != "mapi_status_10" || event.WaitDisconnected || synced {
		t.Fatalf("stale session hidden: %+v", event)
	}
}
