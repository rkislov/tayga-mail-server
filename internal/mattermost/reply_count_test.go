package mattermost

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestReplyCountIndexAndHistory(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			var f *fixture
			if driver == "sqlite" {
				f = setup(t)
			} else {
				st, _ := postgresfixture.Open(t)
				f = setupStore(t, st)
			}
			ctx := context.Background()
			u := f.users[0]
			c, e := f.api.chat.CreateChannel(ctx, u, "reply-index", "Replies", "P")
			if e != nil {
				t.Fatal(e)
			}
			tx, e := f.store.DB().BeginTx(ctx, nil)
			if e != nil {
				t.Fatal(e)
			}
			defer tx.Rollback()
			query := `INSERT INTO chat_posts(id,channel_id,user_id,message,created_at) VALUES(?,?,?,?,?)`
			if driver == "postgres" {
				query = `INSERT INTO chat_posts(id,channel_id,user_id,message,created_at) VALUES($1,$2,$3,$4,$5)`
			}
			stmt, e := tx.PrepareContext(ctx, query)
			if e != nil {
				t.Fatal(e)
			}
			for i := 0; i < 1000; i++ {
				if _, e = stmt.ExecContext(ctx, chat.ID(fmt.Sprintf("root-%d", i)), c.ID, u.ID, strings.Repeat("details", 80), int64(i+1)); e != nil {
					stmt.Close()
					t.Fatal(e)
				}
			}
			stmt.Close()
			if e = tx.Commit(); e != nil {
				t.Fatal(e)
			}
			if _, e = f.store.DB().ExecContext(ctx, `ANALYZE chat_posts`); e != nil {
				t.Fatal(e)
			}
			var plan string
			if driver == "postgres" {
				e = f.store.DB().QueryRowContext(ctx, `EXPLAIN (FORMAT JSON) SELECT (SELECT count(*) FROM chat_posts replies WHERE replies.root_id=p.id AND replies.root_id<>'') FROM chat_posts p WHERE channel_id=$1 ORDER BY created_at DESC,id DESC LIMIT 50`, c.ID).Scan(&plan)
			} else {
				rows, err := f.store.DB().QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT (SELECT count(*) FROM chat_posts replies WHERE replies.root_id=p.id AND replies.root_id<>'') FROM chat_posts p WHERE channel_id=? ORDER BY created_at DESC,id DESC LIMIT 50`, c.ID)
				if err != nil {
					t.Fatal(err)
				}
				for rows.Next() {
					var id, parent, unused int
					var detail string
					if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
						rows.Close()
						t.Fatal(err)
					}
					plan += detail + "\n"
				}
				e = rows.Err()
				rows.Close()
			}
			if e != nil || !strings.Contains(plan, "chat_posts_replies_count") {
				t.Fatal("reply-count partial index not used", plan, e)
			}
			root := chat.ID("root-999")
			for i := 0; i < 3; i++ {
				if _, e = f.api.chat.SendWithFiles(ctx, u, c.ID, root, "reply", fmt.Sprintf("reply-%d", i), nil, nil); e != nil {
					t.Fatal(e)
				}
			}
			posts, e := f.api.chat.Posts(ctx, u, c.ID, 50, 0, 0)
			if e != nil {
				t.Fatal(e)
			}
			found := false
			for _, p := range posts {
				q := `SELECT count(*) FROM chat_posts WHERE root_id=?`
				if driver == "postgres" {
					q = `SELECT count(*) FROM chat_posts WHERE root_id=$1`
				}
				var previous int64
				if e = f.store.DB().QueryRowContext(ctx, q, p.ID).Scan(&previous); e != nil || p.ReplyCount != previous {
					t.Fatal("reply count changed", p.ID, p.ReplyCount, previous, e)
				}
				if p.ID == root {
					found = true
					if p.ReplyCount != 3 {
						t.Fatal(p)
					}
				}
			}
			if !found {
				t.Fatal("root missing from page")
			}
		})
	}
}
