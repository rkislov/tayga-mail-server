package cluster

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	xws "golang.org/x/net/websocket"
)

func TestProxyPayloadBoundariesAndLimits(t *testing.T) {
	for _, limit := range []int64{proxyClientMessageLimit, proxyBackendMessageLimit} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			results := make(chan error, 1)
			payloads := [][]byte{nil, []byte("Привет <>&\n\""), bytes.Repeat([]byte("x"), 4096), bytes.Repeat([]byte("y"), int(limit))}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
				c, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					results <- err
					return
				}
				defer c.Close()
				c.SetReadLimit(limit)
				var buffer bytes.Buffer
				for i, want := range payloads {
					got, err := readProxyPayload(c, &buffer, limit)
					if err != nil {
						results <- err
						return
					}
					if !bytes.Equal(got, want) {
						results <- fmt.Errorf("message %d changed", i)
						return
					}
					// The proxy sends both binary and text JSON inputs as one text message.
					if err = c.WriteMessage(websocket.TextMessage, got); err != nil {
						results <- err
						return
					}
				}
				if _, err = readProxyPayload(c, &buffer, limit); err == nil {
					results <- fmt.Errorf("oversized message accepted")
					return
				}
				results <- nil
			}))
			defer server.Close()
			c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			for i, data := range payloads {
				kind := websocket.TextMessage
				if i%2 != 0 {
					kind = websocket.BinaryMessage
				}
				if err = c.WriteMessage(kind, data); err != nil {
					t.Fatal(err)
				}
				kind, got, err := c.ReadMessage()
				if err != nil || kind != websocket.TextMessage || !bytes.Equal(got, data) {
					t.Fatalf("reply %d: type=%d len=%d err=%v", i, kind, len(got), err)
				}
			}
			// Oversized fragmented messages must be rejected before they are forwarded.
			_ = c.WriteMessage(websocket.TextMessage, bytes.Repeat([]byte("z"), int(limit)+1))
			if err = <-results; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProxyBackendWriterKeepsLargeJSONSingleFrame(t *testing.T) {
	results := make(chan error, 1)
	text := strings.Repeat("x", proxyClientMessageLimit-len(`{"message":""}`))
	payload := []byte(`{"message":"` + text + `"}`)
	if len(payload) != proxyClientMessageLimit {
		t.Fatal("wrong boundary fixture")
	}
	server := httptest.NewServer(xws.Handler(func(c *xws.Conn) {
		defer c.Close()
		c.MaxPayloadBytes = proxyClientMessageLimit
		var got struct {
			Message string `json:"message"`
		}
		err := xws.JSON.Receive(c, &got)
		if err == nil && got.Message != text {
			err = fmt.Errorf("backend received a partial JSON message")
		}
		results <- err
	}))
	defer server.Close()
	dialer := websocket.Dialer{WriteBufferSize: proxyClientMessageLimit, WriteBufferPool: &proxyBackendWriteBuffers}
	headers := make(http.Header)
	headers.Set("Origin", server.URL)
	c, _, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), headers)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = c.WriteMessage(websocket.TextMessage, payload); err != nil {
		t.Fatal(err)
	}
	if err = <-results; err != nil {
		t.Fatal(err)
	}
}

func TestWebSocketProxyOriginAndTLSGate(t *testing.T) {
	f := &WebSocketFrontend{PublicURL: "https://chat.example.test"}
	for _, tc := range []struct {
		origin  string
		allowed bool
	}{{"", true}, {"https://front.test", true}, {"https://CHAT.EXAMPLE.TEST", true}, {"https://other.test", false}, {"null", false}, {":/bad", false}} {
		r := httptest.NewRequest("GET", "https://front.test/api/v4/websocket", nil)
		r.Header.Set("Origin", tc.origin)
		if got := f.allowedOrigin(r); got != tc.allowed {
			t.Fatalf("origin %q: allowed=%v", tc.origin, got)
		}
	}
	for _, insecure := range []bool{false, true} {
		f := &WebSocketFrontend{}
		if insecure {
			f.Directory = &Directory{}
			f.TLS = &tls.Config{InsecureSkipVerify: true}
			f.Authenticate = func(context.Context, string) (string, error) {
				t.Fatal("insecure proxy attempted auth")
				return "", nil
			}
		}
		w := httptest.NewRecorder()
		f.Handler().ServeHTTP(w, httptest.NewRequest("GET", "https://front.test/api/v4/websocket", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatal("unsafe proxy configuration accepted", w.Code)
		}
	}
}
