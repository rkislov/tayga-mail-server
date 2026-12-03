package mattermost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestRESTAdmissionCancellationAndSocketBypass(t *testing.T) {
	f := setup(t)
	f.api.restRequests = make(chan struct{}, 1)
	f.api.restRequests <- struct{}{} // An existing busy REST request.
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest("GET", "/api/v4/users/me", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+f.tokens[0])
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); f.api.ServeHTTP(response, req) }()
	select {
	case <-done:
		t.Fatal("REST bypassed the full lane")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled admission did not return")
	}
	if response.Code != http.StatusServiceUnavailable || len(f.api.restRequests) != 1 {
		t.Fatal("cancelled waiter leaked or consumed an admission slot", response.Code)
	}
	// A long-lived authenticated socket must work while the REST lane is full.
	server := httptest.NewServer(f.api)
	defer server.Close()
	ws, err := websocket.Dial("ws"+server.URL[len("http"):]+"/api/v4/websocket", "", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	ws.SetDeadline(time.Now().Add(time.Second))
	if err = websocket.JSON.Send(ws, map[string]any{"seq": 1, "action": "authentication_challenge", "data": map[string]string{"token": f.tokens[0]}}); err != nil {
		t.Fatal(err)
	}
	var ack, hello map[string]any
	if err = websocket.JSON.Receive(ws, &ack); err != nil || ack["status"] != "OK" {
		t.Fatal("socket blocked by REST", err, ack)
	}
	if err = websocket.JSON.Receive(ws, &hello); err != nil || hello["event"] != "hello" {
		t.Fatal(err, hello)
	}
	<-f.api.restRequests
	// Ordinary requests retain the existing authentication gate after admission.
	response = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/api/v4/users/me", nil)
	f.api.ServeHTTP(response, req)
	if response.Code != http.StatusUnauthorized || len(f.api.restRequests) != 0 {
		t.Fatal("admission bypassed authorization or leaked its slot", response.Code)
	}
}
