package mattermost

import (
	"encoding/json"
	"github.com/tayga/tms/internal/chat"
	"golang.org/x/net/websocket"
	"strconv"
)

// Field order matches encoding/json's sorted keys for the former map payloads.
// This reduces per-recipient map allocation/sorting without changing wire JSON.
type socketBroadcast struct {
	ChannelID string   `json:"channel_id"`
	OmitUsers struct{} `json:"omit_users"`
	TeamID    string   `json:"team_id"`
	UserID    string   `json:"user_id"`
}
type socketEvent struct {
	Broadcast socketBroadcast `json:"broadcast"`
	Data      any             `json:"data"`
	Event     string          `json:"event"`
	Seq       int64           `json:"seq"`
}
type socketPostedData struct {
	ChannelDisplayName string `json:"channel_display_name"`
	ChannelName        string `json:"channel_name"`
	ChannelType        string `json:"channel_type"`
	Mentions           string `json:"mentions"`
	Post               string `json:"post"`
	SenderName         string `json:"sender_name"`
	TeamID             string `json:"team_id"`
}

// Keep the embedded post byte-compatible with postModel without constructing
// and sorting its 17-key map for every recipient of the same broadcast.
type socketPost struct {
	ChannelID     string             `json:"channel_id"`
	CreateAt      int64              `json:"create_at"`
	DeleteAt      int                `json:"delete_at"`
	EditAt        int                `json:"edit_at"`
	FileIDs       []string           `json:"file_ids"`
	Hashtags      string             `json:"hashtags"`
	ID            string             `json:"id"`
	IsPinned      bool               `json:"is_pinned"`
	Message       string             `json:"message"`
	Metadata      socketPostMetadata `json:"metadata"`
	PendingPostID string             `json:"pending_post_id"`
	Props         map[string]any     `json:"props"`
	ReplyCount    int64              `json:"reply_count"`
	RootID        string             `json:"root_id"`
	Type          string             `json:"type"`
	UpdateAt      int64              `json:"update_at"`
	UserID        string             `json:"user_id"`
}
type socketPostMetadata struct {
	Embeds   []map[string]string `json:"embeds,omitempty"`
	Files    any                 `json:"files,omitempty"`
	Priority map[string]any      `json:"priority,omitempty"`
}

func socketPostModel(p chat.Post) socketPost {
	ids := make([]string, 0, len(p.Attachments))
	for _, f := range p.Attachments {
		ids = append(ids, f.ID)
	}
	metadata := socketPostMetadata{Embeds: postEmbeds(p), Priority: postPriority(p)}
	if len(ids) > 0 {
		metadata.Files = fileModels(p.Attachments)
	}
	return socketPost{ChannelID: p.ChannelID, CreateAt: p.CreatedAt, FileIDs: ids, ID: p.ID, Message: p.Message, Metadata: metadata, PendingPostID: p.PendingID, Props: p.Props, ReplyCount: p.ReplyCount, RootID: p.RootID, Type: p.Type, UpdateAt: p.CreatedAt, UserID: chat.ID(p.UserID)}
}

// Only the immutable post representation is shared. Channel labels, permission
// checks, expiry, and each connection's sequence remain per-recipient.
func socketPostJSON(event chat.Event) (string, error) {
	return event.EncodePost("mattermost.post.v4", encodeSocketPost)
}
func encodeSocketPost(post chat.Post) (string, error) {
	raw, err := json.Marshal(socketPostModel(post))
	return string(raw), err
}

// A trusted JSON string literal, prepared from the immutable post before fanout.
// This must never contain authorization, channel labels or a connection sequence.
type quotedSocketPost string

func socketQuotedPostJSON(event chat.Event) (quotedSocketPost, error) {
	value, err := event.EncodePost("mattermost.post.quoted.v4", encodeQuotedSocketPost)
	return quotedSocketPost(value), err
}

func encodeQuotedSocketPost(post chat.Post) (string, error) {
	raw, err := encodeSocketPost(post)
	if err != nil {
		return "", err
	}
	quoted, err := json.Marshal(raw)
	return string(quoted), err
}

type socketPostedLabels struct {
	ChannelDisplayName string `json:"channel_display_name"`
	ChannelName        string `json:"channel_name"`
	ChannelType        string `json:"channel_type"`
	Mentions           string `json:"mentions"`
}

// Only the large, already-escaped post is shared. Encode all mutable labels
// afresh and append this connection's seq without rescanning the post string.
// The two small structs preserve encoding/json's previous sorted key order.
func appendSocketPostedEvent(dst []byte, post quotedSocketPost, channel chat.Channel, seq int64) ([]byte, error) {
	head, err := json.Marshal(struct {
		Broadcast socketBroadcast    `json:"broadcast"`
		Data      socketPostedLabels `json:"data"`
	}{Broadcast: socketBroadcast{ChannelID: channel.ID}, Data: socketPostedLabels{channel.DisplayName, channel.Name, channel.Kind, "[]"}})
	if err != nil {
		return nil, err
	}
	tail, err := json.Marshal(struct {
		SenderName string `json:"sender_name"`
		TeamID     string `json:"team_id"`
	}{TeamID: chat.ID(channel.TenantID)})
	if err != nil {
		return nil, err
	}
	// Drop the two closing braces (data, envelope), then finish the data object.
	dst = append(dst, head[:len(head)-2]...)
	dst = append(dst, `,"post":`...)
	dst = append(dst, post...)
	dst = append(dst, ',')
	dst = append(dst, tail[1:]...)
	dst = append(dst, `,"event":"posted","seq":`...)
	dst = strconv.AppendInt(dst, seq, 10)
	return append(dst, '}'), nil
}

// Message.Send would emit a binary frame for []byte. Keep the existing text
// opcode while bypassing a second JSON encoding of our complete trusted frame.
var socketEncodedText = websocket.Codec{
	Marshal: func(value any) ([]byte, byte, error) {
		data, ok := value.([]byte)
		if !ok {
			return nil, websocket.UnknownFrame, websocket.ErrNotSupported
		}
		return data, websocket.TextFrame, nil
	},
	Unmarshal: websocket.Message.Unmarshal,
}
