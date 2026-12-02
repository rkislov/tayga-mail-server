package mattermost

import (
	"context"
	"testing"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

// History and posting must retain the current membership/domain gate even
// though they no longer calculate channel counters just to check access.
func TestHistoryAndPostingObserveChannelAccess(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var f *fixture
			if backend == "postgres" {
				st, _ := postgresfixture.Open(t)
				f = setupStore(t, st)
			} else {
				f = setup(t)
			}
			ctx := context.Background()
			room, err := f.api.chat.CreateChannel(ctx, f.users[0], "access-private", "Access", "P")
			if err != nil {
				t.Fatal(err)
			}
			if err = f.api.chat.AddMember(ctx, f.users[0], room.ID, chat.ID(f.users[1].ID)); err != nil {
				t.Fatal(err)
			}
			post, err := f.api.chat.Send(ctx, f.users[0], room.ID, "", "private", "access-initial")
			if err != nil {
				t.Fatal(err)
			}
			check := func(ctx context.Context, u *storage.User, allowed bool) {
				t.Helper()
				_, readErr := f.api.chat.Posts(ctx, u, room.ID, 50, 0, 0)
				_, postErr := f.api.chat.Post(ctx, u, post.ID)
				_, sendErr := f.api.chat.Send(ctx, u, room.ID, "", "test", "")
				for _, e := range []error{readErr, postErr, sendErr} {
					if (e == nil) != allowed {
						t.Fatalf("allowed=%v: %v", allowed, e)
					}
				}
			}
			check(ctx, f.users[1], true)
			check(ctx, f.users[2], false)
			check(chat.WithDomainScope(ctx, f.users[3].DomainID), f.users[1], false)
			foreign := *f.users[1]
			foreign.TenantID = f.users[3].TenantID
			check(ctx, &foreign, false)
			if err = f.api.chat.RemoveMember(ctx, f.users[0], room.ID, chat.ID(f.users[1].ID)); err != nil {
				t.Fatal(err)
			}
			check(ctx, f.users[1], false)
			if err = f.api.chat.AddMember(ctx, f.users[0], room.ID, chat.ID(f.users[1].ID)); err != nil {
				t.Fatal(err)
			}
			check(ctx, f.users[1], true)
		})
	}
}
