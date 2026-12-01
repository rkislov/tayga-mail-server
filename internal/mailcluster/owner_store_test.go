package mailcluster

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestBoundOwnerStoreNeverDelegatesToSuccessor(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	ctx := context.Background()
	directory := &cluster.Directory{DB: st.DB(), Timeout: time.Hour}
	if err := directory.Init(ctx); err != nil {
		t.Fatal(err)
	}
	a := cluster.Node{ID: "a", Incarnation: uuid.NewString(), URL: "https://a:8443", Capacity: 1}
	if err := directory.Register(ctx, a); err != nil {
		t.Fatal(err)
	}
	org, err := st.CreateTenant(ctx, "bound")
	if err != nil {
		t.Fatal(err)
	}
	dom, err := st.CreateDomain(ctx, org.ID, "bound.test")
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.CreateUser(ctx, &storage.User{TenantID: org.ID, DomainID: dom.ID, Email: "a@bound.test", LocalPart: "a", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "mail")
	backend := &Backend{Context: ctx, Directory: directory, Node: a, Store: st, Mailstore: mailstore.New(root)}
	attempt, cancel := context.WithCancel(ctx)
	fixed, err := backend.ForOwner(attempt, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = fixed.Deliver("other@bound.test", "INBOX", []byte("wrong scope")); err == nil {
		t.Fatal("foreign filesystem scope accepted")
	}
	cancel()
	if _, _, err = fixed.Deliver(user.Email, "INBOX", []byte("canceled")); !errors.Is(err, context.Canceled) {
		t.Fatalf("ignored attempt cancellation: %v", err)
	}
	fixed, err = backend.ForOwner(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	b := cluster.Node{ID: "b", Incarnation: uuid.NewString(), URL: "https://b:8443", Capacity: 1}
	if err = directory.Register(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err = directory.Fence(ctx, a.ID, a.Incarnation, "test-only prior owner stopped"); err != nil {
		t.Fatal(err)
	}
	if _, err = directory.Resolve(ctx, Account(user.ID)); err != nil {
		t.Fatal(err)
	}
	if _, _, err = fixed.Deliver(user.Email, "INBOX", []byte("late")); !errors.Is(err, cluster.ErrStale) {
		t.Fatalf("fixed owner attempted successor RPC: %v", err)
	}
	if _, err = os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("late/canceled attempt created local tree: %v", err)
	}
}
