package chat

import (
	"context"
	"database/sql"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

type ThreadState struct {
	PostID                                   string
	Following                                bool
	LastViewedAt, LastReplyAt, UnreadReplies int64
	Participants                             []string
}

type ThreadPage struct {
	Before, After                     string
	Limit                             int
	Since                             int64
	Unread, ExcludeDirect, TotalsOnly bool
}

// ThreadReplies returns a page of replies with its root as the first entry.
func (s *Service) ThreadReplies(ctx context.Context, u *storage.User, id, cursor string, at int64, limit int, newer bool) ([]Post, bool, error) {
	root, err := s.Post(ctx, u, id)
	if err != nil {
		return nil, false, err
	}
	if root.RootID != "" {
		root, err = s.Post(ctx, u, root.RootID)
		if err != nil {
			return nil, false, err
		}
	}
	order, comparison := "DESC", "<"
	if newer {
		order, comparison = "ASC", ">"
	}
	query := `SELECT ` + postColumns + ` FROM chat_posts WHERE root_id=?`
	args := []any{root.ID}
	if at > 0 {
		query += ` AND (created_at ` + comparison + ` ?`
		args = append(args, at)
		if cursor != "" {
			query += ` OR (created_at=? AND id ` + comparison + ` ?)`
			args = append(args, at, cursor)
		}
		query += `)`
	}
	query += ` ORDER BY created_at ` + order + `,id ` + order + ` LIMIT ?`
	rows, err := s.db.QueryContext(ctx, s.q(query), append(args, limit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	posts := []Post{root}
	for rows.Next() {
		post, err := scanPost(rows)
		if err != nil {
			return nil, false, err
		}
		posts = append(posts, post)
	}
	hasNext := len(posts) > limit+1
	return posts[:min(len(posts), limit+1)], hasNext, rows.Err()
}

const threadStateQuery = `SELECT p.id,COALESCE(t.following,0),COALESCE(t.last_viewed_at,0),
	COALESCE((SELECT MAX(r.created_at) FROM chat_posts r WHERE r.root_id=p.id AND r.root_id<>''),p.created_at),
	(SELECT COUNT(*) FROM chat_posts r WHERE r.root_id=p.id AND r.root_id<>'' AND r.created_at>COALESCE(t.last_viewed_at,0) AND r.user_id<>?)
	FROM chat_posts p JOIN chat_channels c ON c.id=p.channel_id JOIN chat_members m ON m.channel_id=c.id AND m.user_id=?
	LEFT JOIN chat_thread_members t ON t.post_id=p.id AND t.user_id=m.user_id
	WHERE p.root_id='' AND c.tenant_id=?` + channelDomainPredicate

func threadArgs(u *storage.User, domain string) []any {
	return []any{u.ID, u.ID, u.TenantID, domain, domain}
}

func (s *Service) scanThreadStates(ctx context.Context, query string, args []any) ([]ThreadState, error) {
	rows, err := s.db.QueryContext(ctx, s.q(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ThreadState{}
	for rows.Next() {
		var t ThreadState
		var following int
		if err := rows.Scan(&t.PostID, &following, &t.LastViewedAt, &t.LastReplyAt, &t.UnreadReplies); err != nil {
			return nil, err
		}
		t.Following = following == 1
		t.Participants = []string{}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Service) threadParticipants(ctx context.Context, states []ThreadState) error {
	if len(states) == 0 {
		return nil
	}
	ids := make([]any, 0, len(states))
	indices := make(map[string]int, len(states))
	for i, t := range states {
		ids = append(ids, t.PostID)
		indices[t.PostID] = i
	}
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT root_id,user_id FROM (
		SELECT root_id,user_id,ROW_NUMBER() OVER (PARTITION BY root_id ORDER BY MIN(created_at) DESC,user_id) AS position
		FROM chat_posts WHERE root_id<>'' AND root_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`) GROUP BY root_id,user_id
	) ranked WHERE position<=10 ORDER BY root_id,position DESC`), ids...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var root, author string
		if err := rows.Scan(&root, &author); err != nil {
			return err
		}
		t := &states[indices[root]]
		t.Participants = append(t.Participants, author)
	}
	return rows.Err()
}

func (s *Service) ThreadStates(ctx context.Context, u *storage.User, roots []string) ([]ThreadState, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	args := threadArgs(u, DomainScope(ctx))
	for _, root := range roots {
		args = append(args, root)
	}
	states, err := s.scanThreadStates(ctx, threadStateQuery+` AND p.id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(roots)), ",")+`)`, args)
	if err != nil {
		return nil, err
	}
	return states, s.threadParticipants(ctx, states)
}

func (s *Service) FollowedThreads(ctx context.Context, u *storage.User, options ThreadPage) ([]ThreadState, int64, int64, error) {
	query := `WITH visible_threads(id,following,last_viewed,last_reply,unread) AS (` + threadStateQuery + ` AND t.following=1`
	if options.ExcludeDirect {
		query += ` AND c.kind NOT IN ('D','G')`
	}
	query += `) `
	args := threadArgs(u, DomainScope(ctx))
	var total, unread int64
	err := s.db.QueryRowContext(ctx, s.q(query+`SELECT COUNT(*),COALESCE(SUM(CASE WHEN unread>0 THEN 1 ELSE 0 END),0) FROM visible_threads`), args...).Scan(&total, &unread)
	if err != nil || options.TotalsOnly {
		return nil, total, unread, err
	}
	list := query + `SELECT id,following,last_viewed,last_reply,unread FROM visible_threads WHERE last_reply>=?`
	args = append(args, options.Since)
	if options.Unread {
		list += ` AND unread>0`
	}
	order := "DESC"
	cursor := options.After
	comparison := "<"
	if options.Before != "" {
		cursor, comparison, order = options.Before, ">", "ASC"
	}
	if cursor != "" {
		list += ` AND (last_reply ` + comparison + ` (SELECT last_reply FROM visible_threads WHERE id=?) OR
			(last_reply=(SELECT last_reply FROM visible_threads WHERE id=?) AND id ` + comparison + ` ?))`
		args = append(args, cursor, cursor, cursor)
	}
	list += ` ORDER BY last_reply ` + order + `,id ` + order + ` LIMIT ?`
	states, err := s.scanThreadStates(ctx, list, append(args, options.Limit))
	if err != nil {
		return nil, 0, 0, err
	}
	if options.Before != "" {
		for i, j := 0, len(states)-1; i < j; i, j = i+1, j-1 {
			states[i], states[j] = states[j], states[i]
		}
	}
	return states, total, unread, s.threadParticipants(ctx, states)
}

func (s *Service) SetThreadFollow(ctx context.Context, u *storage.User, rootID string, following bool) error {
	states, err := s.ThreadStates(ctx, u, []string{rootID})
	if err != nil {
		return err
	}
	if len(states) == 0 {
		return storage.ErrNotFound
	}
	follow := 0
	if following {
		follow = 1
	}
	_, err = s.db.ExecContext(ctx, s.q(`INSERT INTO chat_thread_members(post_id,user_id,following,last_viewed_at)
		VALUES(?,?,?,?) ON CONFLICT(post_id,user_id) DO UPDATE SET following=excluded.following`), rootID, u.ID, follow, states[0].LastReplyAt)
	return err
}

func (s *Service) SetThreadRead(ctx context.Context, u *storage.User, rootID string, at int64, unread bool) error {
	states, err := s.ThreadStates(ctx, u, []string{rootID})
	if err != nil {
		return err
	}
	if len(states) == 0 {
		return storage.ErrNotFound
	}
	query := `UPDATE chat_thread_members SET last_viewed_at=? WHERE post_id=? AND user_id=?`
	viewedAt := min(at, states[0].LastReplyAt)
	args := []any{viewedAt, rootID, u.ID}
	if !unread {
		query += ` AND last_viewed_at<?`
		args = append(args, viewedAt)
	}
	_, err = s.db.ExecContext(ctx, s.q(query), args...)
	return err
}

func (s *Service) ReadAllThreads(ctx context.Context, u *storage.User) error {
	_, err := s.db.ExecContext(ctx, s.q(`WITH latest AS (
        SELECT r.root_id AS post_id,MAX(r.created_at) AS viewed_at FROM chat_posts r
        JOIN chat_thread_members t ON t.post_id=r.root_id AND t.user_id=? AND t.following=1
        JOIN chat_channels c ON c.id=r.channel_id JOIN chat_members m ON m.channel_id=c.id AND m.user_id=t.user_id
        WHERE r.root_id<>'' AND c.tenant_id=?`+channelDomainPredicate+` GROUP BY r.root_id
    ) UPDATE chat_thread_members SET last_viewed_at=latest.viewed_at FROM latest
    WHERE chat_thread_members.post_id=latest.post_id AND user_id=? AND last_viewed_at<latest.viewed_at`),
		u.ID, u.TenantID, DomainScope(ctx), DomainScope(ctx), u.ID)
	return err
}

func (s *Service) followThreadAfterReply(ctx context.Context, tx *sql.Tx, p Post) error {
	// Existing explicit opt-outs are preserved when another reply arrives.
	if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO chat_thread_members(post_id,user_id,last_viewed_at)
		SELECT id,user_id,created_at FROM chat_posts WHERE id=? AND user_id<>?
		ON CONFLICT (post_id,user_id) DO NOTHING`), p.RootID, p.UserID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, s.q(`INSERT INTO chat_thread_members(post_id,user_id,last_viewed_at)
		VALUES(?,?,?) ON CONFLICT(post_id,user_id) DO UPDATE SET last_viewed_at=
		CASE WHEN chat_thread_members.last_viewed_at>excluded.last_viewed_at THEN chat_thread_members.last_viewed_at ELSE excluded.last_viewed_at END`), p.RootID, p.UserID, p.CreatedAt)
	return err
}
