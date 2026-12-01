package mailstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type rejectRouter struct{ err error }

func (r rejectRouter) Route(Operation) (Result, bool, error) { return Result{}, false, r.err }

func TestRoutingFailureNeverTouchesLocalMaildir(t *testing.T) {
	s := New(t.TempDir())
	path, _, err := s.Deliver("alice@example.test", "INBOX", []byte("original"))
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("owner unavailable")
	s.SetRouter(rejectRouter{failed})
	if err = s.Delete(path); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if _, _, err = s.Deliver("bob@example.test", "INBOX", []byte("new")); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if _, err = os.Stat(s.Abs(path)); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(s.UserRoot("bob@example.test")); !os.IsNotExist(err) {
		t.Fatalf("local fallback created account: %v", err)
	}
}

func TestRPCScopeRejectsOtherAccountsTraversalAndSymlinks(t *testing.T) {
	s := New(t.TempDir())
	for _, op := range []Operation{
		{Kind: "ensure-user", Email: "bob@example.test"},
		{Kind: "read", Path: "bob@example.test/new/message"},
		{Kind: "read", Path: "../outside@example.test/new/message"},
		{Kind: "ensure-folder", Email: "alice@example.test", Folder: "../../outside"},
		{Kind: "ensure-user"},
		{Kind: "delete"},
		{Kind: "remove-folder", Email: "alice@example.test"},
	} {
		if err := s.ValidateScope(op, "alice@example.test"); err == nil {
			t.Fatalf("accepted %+v", op)
		}
	}
	if _, err := s.EnsureUser("alice@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(s.UserRoot("alice@example.test"), ".Escape")); err != nil {
		t.Fatal(err)
	}
	if err := s.ValidateScope(Operation{Kind: "ensure-folder", Email: "alice@example.test", Folder: "Escape"}, "alice@example.test"); err == nil {
		t.Fatal("accepted folder symlink")
	}
	if err := s.ValidateScope(Operation{Kind: "read", Path: "alice@example.test/.Escape/message"}, "alice@example.test"); err == nil {
		t.Fatal("accepted path symlink")
	}
	if err := s.ValidateScope(Operation{Kind: "ensure-folder", Email: "alice@example.test", Folder: "Sent"}, "alice@example.test"); err != nil {
		t.Fatal(err)
	}
}
