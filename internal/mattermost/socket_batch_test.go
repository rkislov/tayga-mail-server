package mattermost

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestPostgresSocketBatchIsolationAndCancellation(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	f := setupStore(t, st)
	ctx := context.Background()
	for _, token := range f.tokens {
		if _, e := f.api.authenticate(ctx, token); e != nil {
			t.Fatal(e)
		}
	}
	c, e := f.api.chat.CreateChannel(ctx, f.users[0], "batch-private", "Batch private", "P")
	if e != nil {
		t.Fatal(e)
	}
	if e = f.api.chat.AddMember(ctx, f.users[0], c.ID, chat.ID(f.users[1].ID)); e != nil {
		t.Fatal(e)
	}
	// More calls than one batch can hold, with mixed identities/scopes and
	// duplicate tokens. A result must be correlated to its own request.
	start := make(chan struct{})
	fail := make(chan error, 768)
	var wg sync.WaitGroup
	for i := 0; i < 768; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			userIndex := i % len(f.users)
			callCtx := ctx
			if i%7 == 0 {
				callCtx = chat.WithDomainScope(ctx, f.users[3].DomainID)
			}
			if i%11 == 0 {
				cancelCtx, cancel := context.WithCancel(callCtx)
				cancel()
				callCtx = cancelCtx
			}
			user, channel, err := f.api.socketDelivery(callCtx, f.tokens[userIndex], c.ID)
			if i%11 == 0 {
				if err == nil {
					fail <- fmt.Errorf("cancelled call accepted")
				}
				return
			}
			if err != nil {
				fail <- err
				return
			}
			if user.ID != f.users[userIndex].ID || user.TenantID != f.users[userIndex].TenantID || user.DomainID != f.users[userIndex].DomainID {
				fail <- fmt.Errorf("cross-request identity")
				return
			}
			allowed := (userIndex == 0 || userIndex == 1) && i%7 != 0
			if (channel.ID != "") != allowed {
				fail <- fmt.Errorf("cross-request membership %d", i)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(fail)
	for err := range fail {
		t.Error(err)
	}
	// Cancelling all pending callers must not poison the next batch/context.
	for i := 0; i < 3; i++ {
		short, cancel := context.WithTimeout(ctx, 100*time.Microsecond)
		_, _, _ = f.api.socketDelivery(short, f.tokens[0], c.ID)
		cancel()
		user, ch, err := f.api.socketDelivery(ctx, f.tokens[0], c.ID)
		if err != nil || user.ID != f.users[0].ID || ch.ID != c.ID {
			t.Fatal("cancelled batch poisoned next read", err)
		}
	}
	// New statements must observe committed revocation; no cross-event cache.
	if e = f.api.chat.RemoveMember(ctx, f.users[0], c.ID, chat.ID(f.users[1].ID)); e != nil {
		t.Fatal(e)
	}
	user, ch, e := f.api.socketDelivery(ctx, f.tokens[1], c.ID)
	if e != nil || user.ID != f.users[1].ID || ch.ID != "" {
		t.Fatal("revoked membership retained", e)
	}
	for _, token := range []string{f.tokens[0] + "\xff", f.tokens[0] + "\x00", "unknown-token"} {
		if _, _, err := f.api.socketDelivery(ctx, token, c.ID); err == nil {
			t.Fatal("malformed token accepted")
		}
	}
	if _, ch, e = f.api.socketDelivery(ctx, f.tokens[0], c.ID); e != nil || ch.ID != c.ID {
		t.Fatal("bad input poisoned valid reads", e)
	}
}

func TestPostgresSocketBatchPoliciesStayFreshAcrossScopes(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	f := setupStore(t, st)
	ctx := t.Context()
	for _, token := range f.tokens {
		if _, err := f.api.authenticate(ctx, token); err != nil {
			t.Fatal(err)
		}
	}
	set := func(key, value string) {
		t.Helper()
		if err := st.PutSetting(ctx, "mattermost.policy:"+key, value); err != nil {
			t.Fatal(err)
		}
	}
	scopeA := "domain:" + f.users[0].TenantID + ":" + f.users[0].DomainID
	scopeB := "domain:" + f.users[3].TenantID + ":" + f.users[3].DomainID
	set("server", `{"enabled":true}`)
	set("tenant:"+f.users[0].TenantID, `{"enabled":false}`)
	check := func(allowA, allowB bool) {
		t.Helper()
		start := make(chan struct{})
		fail := make(chan error, 768)
		var wg sync.WaitGroup
		for i := 0; i < 768; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				j := i % 4
				u, _, err := f.api.socketDelivery(ctx, f.tokens[j], "")
				want := allowA
				if j == 3 {
					want = allowB
				}
				if (err == nil) != want {
					fail <- fmt.Errorf("scope %d: allowed=%v want %v: %v", j, err == nil, want, err)
					return
				}
				if err == nil && (u.ID != f.users[j].ID || u.TenantID != f.users[j].TenantID || u.DomainID != f.users[j].DomainID) {
					fail <- fmt.Errorf("scope %d: identity crossed batch", j)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		close(fail)
		for err := range fail {
			t.Error(err)
		}
	}
	set(scopeA, `{"enabled":true}`)
	set(scopeB, `{"enabled":false}`)
	check(true, false)
	// Same API and tokens must observe the next statement's committed policies.
	set(scopeA, `{"enabled":false}`)
	set(scopeB, `{"enabled":true}`)
	check(false, true)
	// Full override validation survives deduplication even when Enabled is true.
	set("tenant:"+f.users[3].TenantID, `{"plugins":42}`)
	check(false, false)
}
