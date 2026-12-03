package mattermost

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
	"golang.org/x/net/websocket"
)

func TestPostgresCrossBackendWebSockets(t *testing.T) {
	store, dsn := postgresfixture.Open(t)
	f := setupStore(t, store)
	second := New(store, f.api.auth, nil, "https://chat.example.com")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := f.api.StartCluster(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	if err := second.StartCluster(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(second)
	defer server.Close()
	ws, err := websocket.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/api/v4/websocket", "", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	if err = websocket.JSON.Send(ws, map[string]any{"seq": 1, "action": "authentication_challenge", "data": map[string]string{"token": f.tokens[1]}}); err != nil {
		t.Fatal(err)
	}
	if ack := receive(t, ws); ack["status"] != "OK" {
		t.Fatal(ack)
	}
	if hello := receive(t, ws); hello["event"] != "hello" {
		t.Fatal(hello)
	}
	// PostgreSQL channels are database-wide, not schema-local. An independent
	// installation must neither publish an event here nor close these sockets.
	if _, err = store.DB().ExecContext(ctx, `SELECT pg_notify($1,$2)`, "tayga_chat_posts", chat.ID("another-installation")+"\tforeign-node\t"+strings.Repeat("z", 26)); err != nil {
		t.Fatal(err)
	}
	// Bob on backend 2 cannot see Alice's private channel on backend 1.
	private := f.call(t, "POST", "/channels", f.tokens[0], map[string]string{"team_id": chat.ID(f.users[0].TenantID), "name": "cluster-private", "display_name": "Private", "type": "P"}, 201)
	f.call(t, "POST", "/posts", f.tokens[0], map[string]string{"channel_id": private["id"].(string), "message": "secret"}, 201)
	dm := f.call(t, "POST", "/channels/direct", f.tokens[0], []string{chat.ID(f.users[0].ID), chat.ID(f.users[1].ID)}, 201)
	input := map[string]string{"channel_id": dm["id"].(string), "message": "visible across backends", "pending_post_id": "cluster-once"}
	created := f.call(t, "POST", "/posts", f.tokens[0], input, 201)
	event := receive(t, ws)
	if event["event"] != "posted" {
		t.Fatal(event)
	}
	var post map[string]any
	if err = json.Unmarshal([]byte(event["data"].(map[string]any)["post"].(string)), &post); err != nil {
		t.Fatal(err)
	}
	if post["id"] != created["id"] || post["message"] != "visible across backends" {
		t.Fatalf("cross-node delivery/ACL: %v", event)
	}
	// The same retry must not publish a second event to the remote socket.
	f.call(t, "POST", "/posts", f.tokens[0], input, 201)
	websocket.JSON.Send(ws, map[string]any{"seq": 2, "action": "ping"})
	if response := receive(t, ws); response["status"] != "OK" || response["seq_reply"] != float64(2) {
		t.Fatalf("duplicate publication: %v", response)
	}
	// A bus gap must disconnect clients so they resync authoritative history.
	cancel()
	ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	var unexpected any
	if err = websocket.JSON.Receive(ws, &unexpected); err == nil {
		t.Fatalf("socket survived bus shutdown: %v", unexpected)
	}
}
