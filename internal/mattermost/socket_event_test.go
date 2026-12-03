package mattermost

import (
	"encoding/json"
	"testing"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestSocketEventEncodingMatchesPreviousWire(t *testing.T) {
	posted := socketPostedData{Post: `{"message":"План <&> ","file_ids":[]}`, ChannelType: "P", ChannelName: "plan", ChannelDisplayName: "Ж & <plan>", TeamID: "team", Mentions: "[]"}
	previousPosted := map[string]any{"post": posted.Post, "channel_type": posted.ChannelType, "channel_name": posted.ChannelName, "channel_display_name": posted.ChannelDisplayName, "sender_name": "", "team_id": posted.TeamID, "mentions": "[]"}
	tests := []struct {
		name           string
		data, previous any
	}{{"posted", posted, previousPosted}, {"hello", map[string]any{"server_version": "12.0.0", "connection_id": "id"}, map[string]any{"server_version": "12.0.0", "connection_id": "id"}}, {"custom", map[string]any{"nested": map[string]any{"secret": false, "text": "Ж & < >\n"}}, map[string]any{"nested": map[string]any{"secret": false, "text": "Ж & < >\n"}}}, {"nil-data", map[string]any(nil), map[string]any(nil)}}
	for _, tc := range tests {
		for _, seq := range []int64{0, 1, 1234567890123} {
			previous := map[string]any{"event": tc.name, "data": tc.previous, "broadcast": map[string]any{"channel_id": "channel", "team_id": "", "user_id": "", "omit_users": map[string]bool{}}, "seq": seq}
			want, e := json.Marshal(previous)
			if e != nil {
				t.Fatal(e)
			}
			got, e := json.Marshal(socketEvent{Event: tc.name, Data: tc.data, Broadcast: socketBroadcast{ChannelID: "channel"}, Seq: seq})
			if e != nil || string(got) != string(want) {
				t.Fatalf("wire changed %s/%d: %s vs %s %v", tc.name, seq, got, want, e)
			}
		}
	}
}

func TestSocketPostEncodingMatchesREST(t *testing.T) {
	for _, p := range []chat.Post{
		{},
		{ID: "with-file", Attachments: []chat.Attachment{{ID: "file1", Name: "файл.png", Size: 12, Width: 2, Height: 3, MIMEType: "image/png"}, {ID: "file2"}}, Props: map[string]any{}},
		{ID: "post", ChannelID: "channel", UserID: "user", Message: "Привет <>&\n\"", CreatedAt: 123, Props: map[string]any{"k": true}, ReplyCount: 7},
	} {
		want, err := json.Marshal(postModel(p))
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(socketPostModel(p))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("embedded post changed\ngot %s\nwant %s", got, want)
		}
	}
}

func TestSocketPostJSONPublishedSnapshot(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			var f *fixture
			if driver == "postgres" {
				st, _ := postgresfixture.Open(t)
				f = setupStore(t, st)
			} else {
				f = setup(t)
			}
			ctx := t.Context()
			room, err := f.api.chat.CreateChannel(ctx, f.users[0], "encoded-event", "Encoding", "P")
			if err != nil {
				t.Fatal(err)
			}
			events, stop := f.api.chat.Subscribe()
			defer stop()
			post, err := f.api.chat.SendWithFiles(ctx, f.users[0], room.ID, "", "Привет <>&\n\"", "encode-once", map[string]any{"nested": map[string]any{"k": "original"}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			// Encoding may happen after Send returns. It must see the published snapshot.
			post.Props["nested"].(map[string]any)["k"] = "publisher changed"
			event := <-events
			want, err := json.Marshal(postModel(event.Post))
			if err != nil {
				t.Fatal(err)
			}
			for _, seq := range []int64{0, 1, 1234567} {
				raw, err := socketPostJSON(event)
				if err != nil || raw != string(want) {
					t.Fatal("published post wire changed", raw, err)
				}
				got, err := json.Marshal(socketEvent{Event: "posted", Data: socketPostedData{Post: raw, ChannelType: room.Kind, ChannelName: room.Name, ChannelDisplayName: room.DisplayName, TeamID: chat.ID(room.TenantID), Mentions: "[]"}, Broadcast: socketBroadcast{ChannelID: room.ID}, Seq: seq})
				if err != nil {
					t.Fatal(err)
				}
				previous, err := json.Marshal(map[string]any{"event": "posted", "data": map[string]any{"post": string(want), "channel_type": room.Kind, "channel_name": room.Name, "channel_display_name": room.DisplayName, "team_id": chat.ID(room.TenantID), "sender_name": "", "mentions": "[]"}, "broadcast": map[string]any{"channel_id": room.ID, "omit_users": map[string]bool{}, "team_id": "", "user_id": ""}, "seq": seq})
				if err != nil || string(got) != string(previous) {
					t.Fatalf("posted frame changed\ngot %s\nwant %s", got, previous)
				}
			}
			event.Post.Message = "edited"
			if err = f.api.chat.PublishEvent(event); err != nil {
				t.Fatal(err)
			}
			next := <-events
			raw, err := socketPostJSON(next)
			if err != nil || raw == string(want) {
				t.Fatal("same-ID publication reused old JSON", err)
			}
		})
	}
}
