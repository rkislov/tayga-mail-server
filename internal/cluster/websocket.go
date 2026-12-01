package cluster

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/websocket"
)

// WebSocketFrontend reads the Mattermost authentication challenge before
// selecting an account owner. It preserves JSON message boundaries and does
// not store tokens or put them into URLs/logs.
type WebSocketFrontend struct {
	Directory    *Directory
	TLS          *tls.Config
	PublicURL    string
	Context      context.Context
	Authenticate func(context.Context, string) (string, error)
}

func (f *WebSocketFrontend) Handler() http.Handler {
	return websocket.Server{
		Handshake: func(_ *websocket.Config, r *http.Request) error {
			if f.Directory == nil || f.Authenticate == nil || f.TLS == nil || f.TLS.InsecureSkipVerify {
				return errors.New("cluster websocket unavailable")
			}
			origin := r.Header.Get("Origin")
			if origin == "" {
				return nil
			}
			u, err := url.Parse(origin)
			if err != nil || u.Host == "" {
				return errors.New("invalid origin")
			}
			public, err := url.Parse(f.PublicURL)
			if strings.EqualFold(u.Host, r.Host) || err == nil && public.Host != "" && strings.EqualFold(u.Host, public.Host) {
				return nil
			}
			return errors.New("origin denied")
		},
		Handler: func(client *websocket.Conn) { f.serve(client) },
	}
}

func (f *WebSocketFrontend) serve(client *websocket.Conn) {
	defer client.Close()
	client.MaxPayloadBytes = 64 << 10
	ctx, cancel := context.WithCancel(client.Request().Context())
	defer cancel()
	token := ""
	parts := strings.Fields(client.Request().Header.Get("Authorization"))
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		token = parts[1]
	}
	if token == "" {
		if c, e := client.Request().Cookie("MMAUTHTOKEN"); e == nil {
			token = c.Value
		}
	}
	var challenge struct {
		Seq    int64  `json:"seq"`
		Action string `json:"action"`
		Data   struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	challenged := token == ""
	if challenged {
		client.SetReadDeadline(time.Now().Add(10 * time.Second))
		if err := websocket.JSON.Receive(client, &challenge); err != nil || challenge.Action != "authentication_challenge" {
			return
		}
		token = challenge.Data.Token
	}
	account, err := f.Authenticate(ctx, token)
	if err != nil || account == "" {
		return
	}
	route, err := f.Directory.Resolve(ctx, account)
	if err != nil {
		return
	}
	target, err := url.Parse(route.URL)
	if err != nil {
		return
	}
	target.Scheme = "wss"
	target.Path = client.Request().URL.Path
	target.RawQuery = client.Request().URL.RawQuery
	origin := f.PublicURL
	if origin == "" {
		origin = "https://" + client.Request().Host
	}
	config, err := websocket.NewConfig(target.String(), origin)
	if err != nil {
		return
	}
	config.TlsConfig = f.TLS.Clone()
	config.TlsConfig.ServerName = target.Hostname()
	config.Header = make(http.Header)
	config.Header.Set("Authorization", "Bearer "+token)
	SetRouteHeaders(config.Header, route)
	config.Header.Set(clientAddressHeader, client.Request().RemoteAddr)
	config.Dialer = &net.Dialer{Timeout: 10 * time.Second}
	dialCtx, stopDial := context.WithTimeout(ctx, 10*time.Second)
	upstream, err := config.DialContext(dialCtx)
	stopDial()
	if err != nil {
		return
	}
	defer upstream.Close()
	// Posted events contain JSON embedded inside JSON and can exceed the
	// 64 KiB input limit even for a valid 65,535-byte chat message.
	upstream.MaxPayloadBytes = 2 << 20
	if challenged {
		client.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if websocket.JSON.Send(client, map[string]any{"status": "OK", "seq_reply": challenge.Seq}) != nil {
			return
		}
	}
	client.SetDeadline(time.Time{})
	serverCtx := f.Context
	if serverCtx == nil {
		serverCtx = context.Background()
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-serverCtx.Done():
		}
		client.Close()
		upstream.Close()
	}()
	done := make(chan struct{}, 2)
	copyMessages := func(dst, src *websocket.Conn) {
		defer func() { client.Close(); upstream.Close(); done <- struct{}{} }()
		for {
			var message string
			if websocket.Message.Receive(src, &message) != nil {
				return
			}
			dst.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if websocket.Message.Send(dst, message) != nil {
				return
			}
		}
	}
	go copyMessages(client, upstream)
	go copyMessages(upstream, client)
	<-done
	<-done
}
