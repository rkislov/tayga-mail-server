package mattermost

import (
	"net/http"
	"strconv"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
)

func (s *API) webThreadReplies(w http.ResponseWriter, r *http.Request, u *storage.User, id string) {
	query := r.URL.Query()
	newer := query.Get("direction") == "down" || query.Get("updatesOnly") == "true"
	timestamp := query.Get("fromCreateAt")
	if query.Get("updatesOnly") == "true" {
		timestamp = query.Get("fromUpdateAt")
	}
	limit := 100
	if value := query.Get("perPage"); value != "" {
		size, err := strconv.Atoi(value)
		if err != nil || size < 1 || size > 200 {
			s.failure(w, chat.ErrInvalid)
			return
		}
		limit = size
	}
	var at int64
	if timestamp != "" {
		value, err := strconv.ParseInt(timestamp, 10, 64)
		if err != nil || value < 0 {
			s.failure(w, chat.ErrInvalid)
			return
		}
		at = value
	}
	posts, hasNext, err := s.chat.ThreadReplies(r.Context(), u, id, query.Get("fromPost"), at, limit, newer)
	if err != nil {
		s.failure(w, err)
		return
	}
	s.writePostList(w, r, u, posts, hasNext)
}

func threadParticipants(t chat.ThreadState) []map[string]string {
	participants := make([]map[string]string, 0, len(t.Participants))
	for _, id := range t.Participants {
		participants = append(participants, map[string]string{"id": chat.ID(id)})
	}
	return participants
}

func threadModel(post chat.Post, t chat.ThreadState, reactions []chat.Reaction) map[string]any {
	return map[string]any{"id": t.PostID, "reply_count": post.ReplyCount, "last_reply_at": t.LastReplyAt,
		"last_viewed_at": t.LastViewedAt, "participants": threadParticipants(t), "post": postModelWithReactions(post, reactions),
		"unread_replies": t.UnreadReplies, "unread_mentions": 0, "is_following": t.Following, "delete_at": 0}
}

func (s *API) threadModels(r *http.Request, u *storage.User, states []chat.ThreadState) ([]map[string]any, error) {
	posts := make([]chat.Post, 0, len(states))
	for _, state := range states {
		post, err := s.chat.Post(r.Context(), u, state.PostID)
		if err != nil {
			return nil, err
		}
		posts = append(posts, post)
	}
	reactions, err := s.chat.ReactionsForPosts(r.Context(), posts)
	if err != nil {
		return nil, err
	}
	result := make([]map[string]any, 0, len(posts))
	for i, post := range posts {
		result = append(result, threadModel(post, states[i], reactions[post.ID]))
	}
	return result, nil
}

func (s *API) userThreads(w http.ResponseWriter, r *http.Request, u *storage.User, path []string) {
	ctx := r.Context()
	if len(path) == 0 && r.Method == http.MethodGet {
		query := r.URL.Query()
		limit, _, err := page(r)
		since := int64(0)
		if err == nil && query.Get("since") != "" {
			since, err = strconv.ParseInt(query.Get("since"), 10, 64)
		}
		before, after := query.Get("before"), query.Get("after")
		if err != nil || since < 0 || before != "" && after != "" {
			s.failure(w, chat.ErrInvalid)
			return
		}
		states, total, unread, err := s.chat.FollowedThreads(ctx, u, chat.ThreadPage{
			Before: before, After: after, Limit: limit, Since: since, Unread: query.Get("unread") == "true",
			ExcludeDirect: query.Get("excludeDirect") == "true", TotalsOnly: query.Get("totalsOnly") == "true",
		})
		if err != nil {
			s.failure(w, err)
			return
		}
		threads, err := s.threadModels(r, u, states)
		if err != nil {
			s.failure(w, err)
			return
		}
		write(w, 200, map[string]any{"total": total, "total_unread_threads": unread, "total_unread_mentions": 0,
			"total_unread_urgent_mentions": 0, "threads": threads})
		return
	}
	if len(path) == 0 {
		wrongMethod(w)
		return
	}
	if len(path) == 1 && path[0] == "read" && r.Method == http.MethodPut {
		if err := s.chat.ReadAllThreads(ctx, u); err != nil {
			s.failure(w, err)
			return
		}
		write(w, 200, map[string]string{"status": "OK"})
		return
	}
	root := path[0]
	if len(path) == 2 && path[1] == "following" && (r.Method == http.MethodPut || r.Method == http.MethodDelete) {
		if err := s.chat.SetThreadFollow(ctx, u, root, r.Method == http.MethodPut); err != nil {
			s.failure(w, err)
			return
		}
		write(w, 200, map[string]string{"status": "OK"})
		return
	}
	if len(path) == 3 && path[1] == "read" && r.Method == http.MethodPut {
		at, err := strconv.ParseInt(path[2], 10, 64)
		if err != nil || at < 0 {
			s.failure(w, chat.ErrInvalid)
			return
		}
		if err = s.chat.SetThreadRead(ctx, u, root, at, false); err != nil {
			s.failure(w, err)
			return
		}
	} else if len(path) == 3 && path[1] == "set_unread" && r.Method == http.MethodPost {
		post, err := s.chat.Post(ctx, u, path[2])
		if err != nil {
			s.failure(w, err)
			return
		}
		if post.ID != root && post.RootID != root {
			s.failure(w, chat.ErrInvalid)
			return
		}
		if err = s.chat.SetThreadRead(ctx, u, root, post.CreatedAt-1, true); err != nil {
			s.failure(w, err)
			return
		}
	} else if len(path) != 1 || r.Method != http.MethodGet {
		wrongMethod(w)
		return
	}

	states, err := s.chat.ThreadStates(ctx, u, []string{root})
	if err != nil {
		s.failure(w, err)
		return
	}
	if len(states) == 0 {
		s.failure(w, storage.ErrNotFound)
		return
	}
	threads, err := s.threadModels(r, u, states)
	if err != nil {
		s.failure(w, err)
		return
	}
	write(w, 200, threads[0])
}
