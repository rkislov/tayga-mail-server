package mattermost

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

var socketPostEncodingSink string

// One publication with 2000 encoding consumers; no authentication or network.
// Both cases include the same immutable event snapshot publication cost.
func BenchmarkSocketPostJSONFanout(b *testing.B) {
	cfg := config.Default()
	cfg.Storage.SQLite.Path = filepath.Join(b.TempDir(), "events.db")
	store, err := storage.Open(b.Context(), cfg.Storage)
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	post := chat.Post{ID: "post", ChannelID: "channel", UserID: "author", CreatedAt: 123, Message: "Profile message: " + strings.Repeat("details Ж ", 20), Props: map[string]any{}}
	for _, cached := range []bool{false, true} {
		name := "per-recipient"
		if cached {
			name = "once-per-event"
		}
		b.Run(name, func(b *testing.B) {
			service := chat.New(store)
			if cached {
				service.RegisterPostEncoding("mattermost.post.v4", encodeSocketPost)
			}
			events, stop := service.Subscribe()
			defer stop()
			b.ResetTimer()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if err := service.PublishEvent(chat.Event{Post: post}); err != nil {
					b.Fatal(err)
				}
				event := <-events
				for range 2000 {
					var value string
					var err error
					if cached {
						value, err = socketPostJSON(event)
					} else {
						value, err = encodeSocketPost(event.Post)
					}
					if err != nil {
						b.Fatal(err)
					}
					socketPostEncodingSink = value
				}
			}
		})
	}
}
