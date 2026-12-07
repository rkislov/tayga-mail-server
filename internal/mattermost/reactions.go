package mattermost

import (
	"encoding/json"
	"net/http"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
)

func reactionModel(r chat.Reaction) model.Reaction {
	return model.Reaction{UserId: chat.ID(r.UserID), PostId: r.PostID, EmojiName: r.Emoji, CreateAt: r.CreatedAt, UpdateAt: r.CreatedAt}
}

func reactionModels(in []chat.Reaction) []model.Reaction {
	out := make([]model.Reaction, 0, len(in))
	for _, r := range in {
		out = append(out, reactionModel(r))
	}
	return out
}

func postModelWithReactions(post chat.Post, reactions []chat.Reaction) map[string]any {
	item := postModel(post)
	if len(reactions) > 0 {
		item["metadata"].(map[string]any)["reactions"] = reactionModels(reactions)
		item["has_reactions"] = true
	}
	return item
}

func (s *API) postReactions(w http.ResponseWriter, r *http.Request, u *storage.User, postID string) {
	post, err := s.chat.Post(r.Context(), u, postID)
	if err != nil {
		s.failure(w, err)
		return
	}
	reactions, err := s.chat.ReactionsForPosts(r.Context(), []chat.Post{post})
	if err != nil {
		s.failure(w, err)
		return
	}
	write(w, http.StatusOK, reactionModels(reactions[postID]))
}

func (s *API) saveReaction(w http.ResponseWriter, r *http.Request, u *storage.User, userID, postID, emoji string) {
	if userID != chat.ID(u.ID) {
		s.failure(w, chat.ErrForbidden)
		return
	}
	add := r.Method == http.MethodPost
	result, channelID, changed, err := s.chat.SetReaction(r.Context(), u, postID, emoji, add)
	if err != nil {
		s.failure(w, err)
		return
	}
	reaction := reactionModel(result)
	reaction.ChannelId = channelID
	if changed {
		event := model.WebsocketEventReactionRemoved
		if add {
			event = model.WebsocketEventReactionAdded
		}
		data, _ := json.Marshal(reaction)
		_ = s.chat.PublishEvent(chat.Event{Type: string(event), ChannelID: channelID, Data: map[string]any{"reaction": string(data)}})
	}
	if add {
		write(w, http.StatusCreated, reaction)
	} else {
		write(w, http.StatusOK, map[string]string{"status": "OK"})
	}
}
