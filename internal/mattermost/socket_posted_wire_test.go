package mattermost

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gorilla "github.com/gorilla/websocket"
	"github.com/tayga/tms/internal/chat"
	"golang.org/x/net/websocket"
)

func TestPostedWireMatchesJSONWithFreshLabelsAndSequence(t *testing.T) {
	for _, post := range []chat.Post{
		{},
		{ID: "post", Message: "Привет <>&\n\"\\\u2028\u2029\xff", Props: map[string]any{"nested": map[string]any{"key": "<&>"}}, Attachments: []chat.Attachment{{ID: "file", Name: "файл.png"}}},
		{Message: strings.Repeat("Ж<&>\"\\", 12000)},
	} {
		quoted, err := encodeQuotedSocketPost(post)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := encodeSocketPost(post)
		if err != nil {
			t.Fatal(err)
		}
		var buf []byte
		// Reuse the same prepared post across changing channel labels and seq.
		for i, name := range []string{"old", "Новое <>&\n\"\\\u2028\xff"} {
			c := chat.Channel{ID: "channel", TenantID: "tenant", Name: name, DisplayName: name, Kind: "P"}
			for _, seq := range []int64{0, 1, -1, math.MaxInt64} {
				expected, err := json.Marshal(socketEvent{Event: "posted", Data: socketPostedData{Post: raw, ChannelType: c.Kind, ChannelName: c.Name, ChannelDisplayName: c.DisplayName, TeamID: chat.ID(c.TenantID), Mentions: "[]"}, Broadcast: socketBroadcast{ChannelID: c.ID}, Seq: seq})
				if err != nil {
					t.Fatal(err)
				}
				buf, err = appendSocketPostedEvent(buf[:0], quotedSocketPost(quoted), c, seq)
				if err != nil || string(buf) != string(expected) {
					t.Fatalf("wire differs: labels=%d seq=%d err=%v gotlen=%d wantlen=%d", i, seq, err, len(buf), len(expected))
				}
			}
		}
	}
	if _, err := encodeQuotedSocketPost(chat.Post{Props: map[string]any{"bad": math.NaN()}}); err == nil {
		t.Fatal("encoding error lost")
	}
}

func TestPostedWireUsesTextFrame(t *testing.T) {
	want := []byte(`{"event":"posted","data":{"post":"{\"message\":\"Ж\"}"},"seq":123}`)
	done := make(chan error, 1)
	server := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) { defer c.Close(); done <- socketEncodedText.Send(c, want) }))
	defer server.Close()
	headers := make(http.Header)
	headers.Set("Origin", server.URL)
	c, _, err := gorilla.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), headers)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	kind, got, err := c.ReadMessage()
	if err != nil || kind != gorilla.TextMessage || string(got) != string(want) {
		t.Fatalf("type=%d data=%s err=%v", kind, got, err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if _, _, err = socketEncodedText.Marshal("not bytes"); err == nil {
		t.Fatal("invalid codec input accepted")
	}
}

var postedWireSink []byte

// Component benchmark: identical posted frame and fresh labels, without SQL,
// network or the event publication cost (one post encoding per publication).
func BenchmarkSocketPostedFrame(b *testing.B) {
	post := chat.Post{ID: "post", Message: "Profile message: " + strings.Repeat("details Ж ", 20), Props: map[string]any{}}
	raw, err := encodeSocketPost(post)
	if err != nil {
		b.Fatal(err)
	}
	quoted, err := encodeQuotedSocketPost(post)
	if err != nil {
		b.Fatal(err)
	}
	c := chat.Channel{ID: "channel", TenantID: "tenant", Name: "town-square", DisplayName: "Town square", Kind: "O"}
	for _, prepared := range []bool{false, true} {
		name := "previous"
		if prepared {
			name = "quoted-post-and-reused-frame"
		}
		b.Run(name, func(b *testing.B) {
			var buf []byte
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if prepared {
					buf, err = appendSocketPostedEvent(buf[:0], quotedSocketPost(quoted), c, int64(i))
				} else {
					buf, err = json.Marshal(socketEvent{Event: "posted", Data: socketPostedData{Post: raw, ChannelType: c.Kind, ChannelName: c.Name, ChannelDisplayName: c.DisplayName, TeamID: chat.ID(c.TenantID), Mentions: "[]"}, Broadcast: socketBroadcast{ChannelID: c.ID}, Seq: int64(i)})
				}
				if err != nil {
					b.Fatal(err)
				}
				postedWireSink = buf
			}
		})
	}
}
