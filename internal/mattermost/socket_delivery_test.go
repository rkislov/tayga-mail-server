package mattermost

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/mmsettings"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
	"golang.org/x/net/websocket"
)

func TestSocketDeliveryFreshAuthorization(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			var f *fixture
			if driver == "sqlite" {
				f = setup(t)
			} else {
				st, _ := postgresfixture.Open(t)
				f = setupStore(t, st)
			}
			ctx := context.Background()
			u := f.users[0]
			token := f.tokens[0]
			sql := func(q string, args ...any) {
				t.Helper()
				if driver == "postgres" {
					n := 0
					var b strings.Builder
					for _, c := range q {
						if c == '?' {
							n++
							b.WriteString("$" + strconv.Itoa(n))
						} else {
							b.WriteRune(c)
						}
					}
					q = b.String()
				}
				if _, e := f.store.DB().ExecContext(ctx, q, args...); e != nil {
					t.Fatal(e)
				}
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			retry := New(f.store, f.api.auth, nil, "")
			if _, _, e := retry.socketDelivery(cancelled, token, ""); e == nil {
				t.Fatal("cancelled preparation accepted")
			}
			if _, _, e := f.api.socketDelivery(ctx, token, ""); e != nil {
				t.Fatal("live OAuth session not registered", e)
			}
			if _, _, e := retry.socketDelivery(ctx, token, ""); e != nil {
				t.Fatal("transient preparation error cached", e)
			}
			expired, e := f.store.GetOAuthTokenByAccess(ctx, f.tokens[2])
			if e != nil {
				t.Fatal(e)
			}
			sql(`UPDATE oauth_tokens SET expires_at=? WHERE id=?`, time.Now().Add(-time.Hour), expired.ID)
			if _, _, e = f.api.socketDelivery(ctx, f.tokens[2], ""); e == nil {
				t.Fatal("expired unregistered token revived")
			}
			if _, e = f.api.chat.Session(ctx, expired.ID); e == nil {
				t.Fatal("expired token acquired session")
			}
			if _, e := f.api.authenticate(ctx, token); e != nil {
				t.Fatal(e)
			}
			c, e := f.api.chat.CreateChannel(ctx, u, "fresh-socket", "Fresh", "P")
			if e != nil {
				t.Fatal(e)
			}
			check := func(wantSession, wantChannel bool) {
				t.Helper()
				user, channel, err := f.api.socketDelivery(ctx, token, c.ID)
				if (err == nil) != wantSession {
					t.Fatalf("valid session=%v want %v: %v", err == nil, wantSession, err)
				}
				if err == nil {
					if user.ID != u.ID || user.TenantID != u.TenantID || user.DomainID != u.DomainID {
						t.Fatal("scope changed")
					}
					if (channel.ID != "") != wantChannel {
						t.Fatal("membership changed", channel)
					}
					if channel.ID != "" && (channel.Name != c.Name || channel.DisplayName != c.DisplayName || channel.Kind != c.Kind) {
						t.Fatal("channel metadata changed")
					}
				}
			}
			check(true, true)
			// The native adapter authorization may outlive access-token expiry.
			backing, e := f.store.GetOAuthTokenByAccess(ctx, token)
			if e != nil {
				t.Fatal(e)
			}
			sql(`UPDATE oauth_tokens SET expires_at=? WHERE id=?`, time.Now().Add(-time.Hour), backing.ID)
			check(true, true)
			sql(`UPDATE chat_members SET last_viewed_at=123 WHERE channel_id=? AND user_id=?`, c.ID, u.ID)
			check(true, true)
			sql(`DELETE FROM chat_members WHERE channel_id=? AND user_id=?`, c.ID, u.ID)
			check(true, false)
			sql(`INSERT INTO chat_members(channel_id,user_id) VALUES(?,?)`, c.ID, u.ID)
			check(true, true)
			c.Name = "renamed-socket"
			c.DisplayName = "Renamed"
			sql(`UPDATE chat_channels SET name=?,display_name=? WHERE id=?`, c.Name, c.DisplayName, c.ID)
			check(true, true)
			sql(`UPDATE chat_sessions SET last_activity_at=0 WHERE session_id=?`, backing.ID)
			check(true, true)
			session, e := f.api.chat.Session(ctx, backing.ID)
			if e != nil || session.LastActivityAt == 0 {
				t.Fatal("activity not refreshed", e)
			}
			before := session.LastActivityAt
			check(true, true)
			session, e = f.api.chat.Session(ctx, backing.ID)
			if e != nil || session.LastActivityAt != before {
				t.Fatal("activity refresh not throttled", e)
			}
			for _, policies := range [][3]string{{`{"enabled":false}`, `{"enabled":true}`, `{}`}, {`{"enabled":true}`, `{}`, `{"enabled":false}`}, {`{"plugins_enabled":false}`, `{}`, `{"plugins":{"fixture":{"enabled":true}}}`}, {`{}`, `{}`, `{"plugins":42}`}, {`{}`, `{}`, ``}} {
				for i, key := range []string{"server", "tenant:" + u.TenantID, "domain:" + u.TenantID + ":" + u.DomainID} {
					if e = f.store.PutSetting(ctx, "mattermost.policy:"+key, policies[i]); e != nil {
						t.Fatal(e)
					}
				}
				policy, err := f.api.policy.Resolve(ctx, userScope(u))
				check(err == nil && policy.Enabled, true)
			}
			for _, key := range []string{"server", "tenant:" + u.TenantID, "domain:" + u.TenantID + ":" + u.DomainID} {
				if e = f.store.PutSetting(ctx, "mattermost.policy:"+key, `{}`); e != nil {
					t.Fatal(e)
				}
			}
			check(true, true)
			if e = f.store.UpdateUserEnabled(ctx, u.ID, false); e != nil {
				t.Fatal(e)
			}
			check(false, false)
			if e = f.store.UpdateUserEnabled(ctx, u.ID, true); e != nil {
				t.Fatal(e)
			}
			check(true, true)
			sql(`UPDATE users SET tenant_id=?,domain_id=? WHERE id=?`, f.users[3].TenantID, f.users[3].DomainID, u.ID)
			check(false, false)
			sql(`UPDATE users SET tenant_id=?,domain_id=? WHERE id=?`, u.TenantID, u.DomainID, u.ID)
			check(true, true)
			sql(`UPDATE chat_sessions SET expires_at=? WHERE session_id=?`, time.Now().Add(-time.Second).UnixMilli(), backing.ID)
			check(false, false)
			sql(`UPDATE chat_sessions SET expires_at=? WHERE session_id=?`, time.Now().Add(time.Hour).UnixMilli(), backing.ID)
			check(true, true)
			if e = f.store.DeleteOAuthToken(ctx, backing.ID); e != nil {
				t.Fatal(e)
			}
			check(false, false)
		})
	}
}

func TestSocketDeliveryMembershipAndPolicyRevokedWhileConnected(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	c, e := f.api.chat.CreateChannel(ctx, f.users[0], "live-delivery", "Live", "P")
	if e != nil {
		t.Fatal(e)
	}
	if e = f.api.chat.AddMember(ctx, f.users[0], c.ID, chat.ID(f.users[1].ID)); e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(f.api)
	defer server.Close()
	ws, e := websocket.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/api/v4/websocket", "", server.URL)
	if e != nil {
		t.Fatal(e)
	}
	defer ws.Close()
	if e = websocket.JSON.Send(ws, map[string]any{"seq": 1, "action": "authentication_challenge", "data": map[string]string{"token": f.tokens[1]}}); e != nil {
		t.Fatal(e)
	}
	if got := receive(t, ws); got["status"] != "OK" {
		t.Fatal(got)
	}
	if got := receive(t, ws); got["event"] != "hello" {
		t.Fatal(got)
	}
	send := func(text string) {
		t.Helper()
		if _, e = f.api.chat.SendWithFiles(ctx, f.users[0], c.ID, "", text, text, nil, nil); e != nil {
			t.Fatal(e)
		}
	}
	send("visible-before")
	if got := receive(t, ws); got["event"] != "posted" {
		t.Fatal(got)
	}
	if e = f.api.chat.RemoveMember(ctx, f.users[0], c.ID, chat.ID(f.users[1].ID)); e != nil {
		t.Fatal(e)
	}
	send("hidden-after-removal")
	if e = f.api.chat.PublishEvent(chat.Event{Type: "delivery-barrier", UserID: chat.ID(f.users[1].ID)}); e != nil {
		t.Fatal(e)
	}
	if got := receive(t, ws); got["event"] != "delivery-barrier" {
		t.Fatal("membership revocation leaked event", got)
	}
	if e = f.api.chat.AddMember(ctx, f.users[0], c.ID, chat.ID(f.users[1].ID)); e != nil {
		t.Fatal(e)
	}
	send("visible-after-rejoin")
	if got := receive(t, ws); got["event"] != "posted" {
		t.Fatal(got)
	} else {
		var p map[string]any
		if e = json.Unmarshal([]byte(got["data"].(map[string]any)["post"].(string)), &p); e != nil || p["message"] != "visible-after-rejoin" {
			t.Fatal(p, e)
		}
	}
	disabled := false
	if e = f.api.policy.Save(ctx, userScope(f.users[1]), mmsettings.Overrides{Enabled: &disabled}); e != nil {
		t.Fatal(e)
	}
	send("hidden-after-policy")
	ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	var got any
	if e = websocket.JSON.Receive(ws, &got); e == nil {
		t.Fatal("disabled policy delivered event", got)
	}
}
