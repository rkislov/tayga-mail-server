package chat

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/tayga/tms/internal/storage"
)

var reactionEmojiName = regexp.MustCompile(`^[a-zA-Z0-9_+-]{1,64}$`)

type Reaction struct {
	PostID, UserID, Emoji string
	CreatedAt             int64
}

// ReactionsForPosts is used with the bounded IDs from authorized history reads.
func (s *Service) ReactionsForPosts(ctx context.Context, posts []Post) (map[string][]Reaction, error) {
	out := make(map[string][]Reaction)
	if len(posts) == 0 {
		return out, nil
	}
	ids := make([]any, 0, len(posts))
	for _, p := range posts {
		ids = append(ids, p.ID)
	}
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT post_id,user_id,emoji_name,created_at FROM chat_post_reactions WHERE post_id IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`) ORDER BY created_at,user_id,emoji_name`), ids...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Reaction
		if err := rows.Scan(&r.PostID, &r.UserID, &r.Emoji, &r.CreatedAt); err != nil {
			return nil, err
		}
		out[r.PostID] = append(out[r.PostID], r)
	}
	return out, rows.Err()
}

func (s *Service) SetReaction(ctx context.Context, u *storage.User, postID, emoji string, add bool) (Reaction, string, bool, error) {
	var r Reaction
	if !reactionEmojiName.MatchString(emoji) {
		return r, "", false, ErrInvalid
	}
	post, err := s.Post(ctx, u, postID)
	if err != nil {
		return r, "", false, err
	}
	r = Reaction{PostID: postID, UserID: u.ID, Emoji: emoji, CreatedAt: time.Now().UnixMilli()}
	if !add {
		result, err := s.db.ExecContext(ctx, s.q(`DELETE FROM chat_post_reactions WHERE post_id=? AND user_id=? AND emoji_name=?
			AND EXISTS (SELECT 1 FROM chat_members WHERE channel_id=? AND user_id=?)`), postID, u.ID, emoji, post.ChannelID, u.ID)
		if err != nil {
			return r, "", false, err
		}
		count, err := result.RowsAffected()
		return r, post.ChannelID, count > 0, err
	}
	result, err := s.db.ExecContext(ctx, s.q(`INSERT INTO chat_post_reactions(post_id,user_id,emoji_name,created_at)
		SELECT ?,?,?,? WHERE EXISTS (SELECT 1 FROM chat_members WHERE channel_id=? AND user_id=?)
		ON CONFLICT (post_id,user_id,emoji_name) DO NOTHING`), postID, u.ID, emoji, r.CreatedAt, post.ChannelID, u.ID)
	if err != nil {
		return r, "", false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count > 0 {
		return r, post.ChannelID, count > 0, err
	}
	err = s.db.QueryRowContext(ctx, s.q(`SELECT r.created_at FROM chat_post_reactions r
		JOIN chat_members m ON m.channel_id=? AND m.user_id=r.user_id WHERE r.post_id=? AND r.user_id=? AND r.emoji_name=?`),
		post.ChannelID, postID, u.ID, emoji).Scan(&r.CreatedAt)
	return r, post.ChannelID, false, err
}
