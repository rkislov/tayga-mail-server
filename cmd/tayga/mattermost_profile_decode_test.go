//go:build darwin || linux

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func profileDecodeFixture(b *testing.B) []byte {
	b.Helper()
	post, _ := json.Marshal(map[string]any{"message": "Profile message: " + strings.Repeat("details Ж <>& ", 20), "props": map[string]any{}, "id": "post", "channel_id": "channel"})
	raw, err := json.Marshal(map[string]any{"event": "posted", "seq": 123, "broadcast": map[string]any{"channel_id": "channel", "omit_users": map[string]bool{}, "team_id": "", "user_id": ""}, "data": map[string]any{"post": string(post), "channel_name": "Town square", "channel_display_name": "Общий канал <>&", "channel_type": "O", "mentions": "[]", "team_id": "team", "sender_name": ""}})
	if err != nil {
		b.Fatal(err)
	}
	return raw
}

func BenchmarkProfileSocketDecode(b *testing.B) {
	raw := profileDecodeFixture(b)
	for _, typed := range []bool{false, true} {
		b.Run(fmt.Sprintf("typed=%t", typed), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var postRaw string
				if typed {
					var event profileSocketEvent
					if err := json.Unmarshal(raw, &event); err != nil || event.Seq == nil || *event.Seq != 123 {
						b.Fatal(err)
					}
					postRaw = event.Data.Post
				} else {
					var event map[string]any
					if err := json.Unmarshal(raw, &event); err != nil || event["seq"] != float64(123) {
						b.Fatal(err)
					}
					postRaw = event["data"].(map[string]any)["post"].(string)
				}
				var post struct {
					Message string `json:"message"`
				}
				if err := json.Unmarshal([]byte(postRaw), &post); err != nil || !strings.HasPrefix(post.Message, "Profile message:") {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestProfileSocketDecodeRejectsMalformedFrames(t *testing.T) {
	for _, raw := range []string{`{"event":"posted","seq":1`, `{"event":"posted","seq":"one","data":{"post":"{}"}}`, `{"event":"posted","seq":1,"data":{"post":123}}`, `{"event":"posted","seq":1} trailing`} {
		var event profileSocketEvent
		if err := json.Unmarshal([]byte(raw), &event); err == nil {
			t.Fatalf("malformed frame accepted %q", raw)
		}
	}
	var event profileSocketEvent
	if err := json.Unmarshal([]byte(`{"event":"posted","data":{"post":"{}"}}`), &event); err != nil || event.Seq != nil {
		t.Fatal("missing sequence not detectable", err)
	}
}
