package chat

import (
	"context"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
	"testing"
	"time"
)

func TestClusterReplicatesRichEvents(t *testing.T) {
	st, dsn := postgresfixture.Open(t)
	a, b := New(st), New(st)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, s := range []*Service{a, b} {
		if err := s.StartCluster(ctx, dsn); err != nil {
			t.Fatal(err)
		}
	}
	events, stop := b.Subscribe()
	defer stop()
	want := Event{Type: "post_edited", ChannelID: "channel", UserID: "restricted-user", OmitUsers: map[string]bool{"excluded": true}, Data: map[string]any{"post": "with attachment"}}
	if err := a.PublishEvent(want); err != nil {
		t.Fatal(err)
	}
	select {
	case got, ok := <-events:
		if !ok || got.Type != want.Type || got.ChannelID != want.ChannelID || got.UserID != want.UserID || !got.OmitUsers["excluded"] || got.Data["post"] != want.Data["post"] {
			t.Fatalf("rich event lost audience or payload: %#v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("event did not reach other backend")
	}
	var count int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_cluster_events`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("event journal: %d %v", count, err)
	}
}
