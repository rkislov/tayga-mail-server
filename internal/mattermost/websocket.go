package mattermost

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
	"golang.org/x/net/websocket"
)

const ConnectionProtocol = "Mattermost WebSocket"

// A fresh hello/connection_id on reconnect requires the client to resync REST
// history. This prototype does not advertise event replay across connections.
func (s *API) websocket(w http.ResponseWriter, r *http.Request) {
	server := websocket.Server{
		Handshake: func(c *websocket.Config, r *http.Request) error {
			origin := r.Header.Get("Origin")
			if origin == "" {
				return nil
			}
			o, err := url.Parse(origin)
			if err != nil || o.Host == "" {
				return fmt.Errorf("invalid origin")
			}
			if strings.EqualFold(o.Host, r.Host) {
				return nil
			}
			base, err := url.Parse(s.siteURL)
			if err == nil && base.Host != "" && strings.EqualFold(o.Host, base.Host) {
				return nil
			}
			return fmt.Errorf("origin denied")
		},
		Handler: func(ws *websocket.Conn) { s.serveSocket(ws, r) },
	}
	server.ServeHTTP(w, r)
}
func (s *API) serveSocket(ws *websocket.Conn, r *http.Request) {
	defer ws.Close()
	ws.MaxPayloadBytes = 64 << 10
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// Subscribe before authentication/history fetch to avoid a handshake gap.
	events, unsubscribe := s.chat.Subscribe()
	defer unsubscribe()
	type request struct {
		Seq    int64  `json:"seq"`
		Action string `json:"action"`
		Data   struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	token := sessionToken(r)
	challengeSeq := int64(0)
	challenged := token == ""
	if token == "" {
		_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		var req request
		if err := websocket.JSON.Receive(ws, &req); err != nil || req.Action != "authentication_challenge" {
			return
		}
		token = req.Data.Token
		challengeSeq = req.Seq
	}
	u, err := s.authenticate(ctx, token)
	if err != nil {
		return
	}
	policy, e := s.policy.Resolve(ctx, userScope(u))
	if e != nil || !policy.Enabled || !storage.ServiceAllowed(ctx, s.store, u, "mattermost") {
		return
	}

	if u.AuthSource != "bot" {
		if err = s.chat.EnsureDefault(ctx, u); err != nil {
			return
		}
	}
	var writeMu sync.Mutex
	send := func(value any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return websocket.JSON.Send(ws, value)
	}
	seq := int64(0)
	event := func(name string, data any, channelID string) error {
		e := socketEvent{Event: name, Data: data, Broadcast: socketBroadcast{ChannelID: channelID}, Seq: seq}
		seq++
		return send(e)
	}
	if challenged {
		if send(map[string]any{"status": "OK", "seq_reply": challengeSeq}) != nil {
			return
		}
	}
	connectionID := s.auth.TrackSession(u, ConnectionProtocol, r.RemoteAddr, r.UserAgent(), storage.NewID(), true, ws.Close)
	defer s.auth.ForgetSession(connectionID)
	if event("hello", map[string]any{"server_version": CompatibilityVersion, "connection_id": chat.ID(fmt.Sprintf("%s:%d", u.ID, time.Now().UnixNano()))}, "") != nil {
		return
	}
	_ = ws.SetReadDeadline(time.Now().Add(90 * time.Second))
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer ws.Close()
		defer cancel()
		var actionUser storage.User
		for {
			var req request
			if websocket.JSON.Receive(ws, &req) != nil {
				return
			}
			_ = ws.SetReadDeadline(time.Now().Add(90 * time.Second))
			if _, _, err := s.socketDeliveryInto(ctx, token, "", &actionUser); err != nil {
				return
			}
			if req.Action == "ping" {
				s.auth.TouchSession(connectionID, "")
				if send(map[string]any{"status": "OK", "seq_reply": req.Seq, "data": map[string]string{"text": "pong"}}) != nil {
					return
				}
			} else {
				if send(map[string]any{"status": "FAIL", "seq_reply": req.Seq, "error": map[string]any{"id": "tms.mattermost.unsupported", "message": "Unsupported websocket action", "status_code": 501}}) != nil {
					return
				}
			}
		}
	}()
	var recipientUser storage.User
	var postedPayload []byte
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			if _, _, err := s.socketDeliveryInto(ctx, token, "", &recipientUser); err != nil {
				return
			}
		case ev, ok := <-events:
			if !ok {
				return
			}
			channelID := ev.ChannelID
			if ev.Type == "" {
				channelID = ev.Post.ChannelID
			}
			current, c, err := s.socketDeliveryInto(ctx, token, channelID, &recipientUser)
			if err != nil {
				return
			}
			if ev.Type != "" {
				id := chat.ID(current.ID)
				if (ev.UserID != "" && ev.UserID != id) || (ev.TeamID != "" && ev.TeamID != chat.ID(current.TenantID)) || (ev.DomainID != "" && ev.DomainID != current.DomainID) || ev.OmitUsers[id] {
					continue
				}
				if ev.ChannelID != "" && c.ID == "" {
					continue
				}
				if event(ev.Type, ev.Data, ev.ChannelID) != nil {
					return
				}
				continue
			}
			if c.ID == "" {
				continue
			}
			raw, err := socketQuotedPostJSON(ev)
			if err != nil {
				return
			}
			postedPayload, err = appendSocketPostedEvent(postedPayload[:0], raw, c, seq)
			if err != nil {
				return
			}
			seq++
			writeMu.Lock()
			_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
			err = socketEncodedText.Send(ws, postedPayload)
			writeMu.Unlock()
			if err != nil {
				return
			}
			if cap(postedPayload) > 16<<10 {
				postedPayload = nil
			}

		}
	}
}
