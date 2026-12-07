package cluster

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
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
	DeviceCookie string
}

const (
	proxyClientMessageLimit  = 64 << 10
	proxyBackendMessageLimit = 2 << 20
	proxyWriteBufferSize     = 4096
	proxyRetainedPayload     = 16 << 10
)

// Pools are separate because Gorilla requires one pool per write-buffer size.
// A client-side writer must hold the whole allowed message to emit a single
// frame: the backend's x/net JSON codec does not reassemble continuation frames.
var proxyServerWriteBuffers sync.Pool
var proxyBackendWriteBuffers sync.Pool

func (f *WebSocketFrontend) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.Directory == nil || f.Authenticate == nil || f.TLS == nil || f.TLS.InsecureSkipVerify {
			http.Error(w, "cluster websocket unavailable", http.StatusServiceUnavailable)
			return
		}
		upgrader := websocket.Upgrader{HandshakeTimeout: 10 * time.Second, ReadBufferSize: 4096, WriteBufferSize: proxyWriteBufferSize, WriteBufferPool: &proxyServerWriteBuffers, CheckOrigin: f.allowedOrigin}
		client, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		f.serve(client, r)
	})
}

func (f *WebSocketFrontend) allowedOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	public, e := url.Parse(f.PublicURL)
	return strings.EqualFold(u.Host, r.Host) || e == nil && public.Host != "" && strings.EqualFold(u.Host, public.Host)
}

func (f *WebSocketFrontend) serve(client *websocket.Conn, r *http.Request) {
	defer closeProxySocket(client)
	client.SetReadLimit(proxyClientMessageLimit)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	token := ""
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		token = parts[1]
	}
	if token == "" {
		if c, e := r.Cookie("MMAUTHTOKEN"); e == nil {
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
		var payload bytes.Buffer
		data, err := readProxyPayload(client, &payload, proxyClientMessageLimit)
		if err != nil || json.Unmarshal(data, &challenge) != nil || challenge.Action != "authentication_challenge" {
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
	target.Path = r.URL.Path
	target.RawQuery = r.URL.RawQuery
	origin := f.PublicURL
	if origin == "" {
		origin = "https://" + r.Host
	}
	tlsConfig := f.TLS.Clone()
	tlsConfig.ServerName = target.Hostname()
	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+token)
	if f.DeviceCookie != "" {
		if cookie, err := r.Cookie(f.DeviceCookie); err == nil {
			headers.Set("Cookie", cookie.String())
		}
	}
	headers.Set("Origin", origin)
	SetRouteHeaders(headers, route)
	headers.Set(clientAddressHeader, r.RemoteAddr)
	dialer := websocket.Dialer{TLSClientConfig: tlsConfig, NetDialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, HandshakeTimeout: 10 * time.Second, ReadBufferSize: 4096, WriteBufferSize: proxyClientMessageLimit, WriteBufferPool: &proxyBackendWriteBuffers}
	dialCtx, stopDial := context.WithTimeout(ctx, 10*time.Second)
	upstream, _, err := dialer.DialContext(dialCtx, target.String(), headers)
	stopDial()
	if err != nil {
		return
	}
	defer closeProxySocket(upstream)
	// Posted events contain JSON embedded inside JSON and can exceed the
	// 64 KiB input limit even for a valid 65,535-byte chat message.
	upstream.SetReadLimit(proxyBackendMessageLimit)
	if challenged {
		client.SetWriteDeadline(time.Now().Add(10 * time.Second))
		data, _ := json.Marshal(map[string]any{"status": "OK", "seq_reply": challenge.Seq})
		if client.WriteMessage(websocket.TextMessage, data) != nil {
			return
		}
	}
	client.SetReadDeadline(time.Time{})
	serverCtx := f.Context
	if serverCtx == nil {
		serverCtx = context.Background()
	}
	var closeOnce sync.Once
	closeBoth := func() { closeOnce.Do(func() { closeProxySocket(client); closeProxySocket(upstream) }) }
	defer closeBoth()
	go func() {
		select {
		case <-ctx.Done():
		case <-serverCtx.Done():
		}
		closeBoth()
	}()
	done := make(chan struct{}, 2)
	copyMessages := func(dst, src *websocket.Conn, limit int64) {
		defer func() { closeBoth(); done <- struct{}{} }()
		var payload bytes.Buffer
		for {
			data, err := readProxyPayload(src, &payload, limit)
			if err != nil {
				return
			}
			dst.SetWriteDeadline(time.Now().Add(10 * time.Second))
			// Preserve the old text output even for a binary JSON input message.
			if dst.WriteMessage(websocket.TextMessage, data) != nil {
				return
			}
			// A rare large message must not pin up to 2MiB on every idle connection.
			if payload.Cap() > proxyRetainedPayload {
				payload = bytes.Buffer{}
			}
		}
	}
	go copyMessages(client, upstream, proxyBackendMessageLimit)
	go copyMessages(upstream, client, proxyClientMessageLimit)
	<-done
	<-done
}

// Read and validate a complete message before forwarding any bytes. Reusing the
// buffer avoids io.ReadAll's per-message growth; the extra limit also bounds
// decoded/fragmented payloads. Control frames remain handled by the WS library.
func readProxyPayload(c *websocket.Conn, payload *bytes.Buffer, limit int64) ([]byte, error) {
	_, reader, err := c.NextReader()
	if err != nil {
		return nil, err
	}
	payload.Reset()
	bounded := io.LimitedReader{R: reader, N: limit + 1}
	if _, err = payload.ReadFrom(&bounded); err != nil {
		return nil, err
	}
	if int64(payload.Len()) > limit {
		return nil, errors.New("websocket proxy message too large")
	}
	return payload.Bytes(), nil
}

func closeProxySocket(c *websocket.Conn) {
	_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	_ = c.Close()
}
