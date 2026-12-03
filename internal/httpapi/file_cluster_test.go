package httpapi

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/tayga/tms/internal/mailstore"
)

func TestClusterServicePaths(t *testing.T) {
	for _, path := range []string{"/api/v1/files", "/api/v1/files/uploads/id", "/dav/files/a", "/dav/shared/a", "/dav/spaces/a", "/api/v1/me/avatar", "/api/v1/calendar/subscriptions", "/calendar-download/id", "/api/v1/mail/send", "/api/v1/mail/attachments", "/api/v1/mail/messages/id/attachments/id/prepare", "/wopi/files/id", "/s/token"} {
		if !IsFileServicePath(path) {
			t.Errorf("file path missed: %s", path)
		}
	}
	for _, path := range []string{"/api/v1/files-other", "/api/v1/mail/messages/id", "/api/v1/mail/attachments-other", "/api/v1/me", "/api/v1/calendar/events", "/dav/cal/user", "/dav/card/user", "/settings"} {
		if IsFileServicePath(path) {
			t.Errorf("unexpected file path: %s", path)
		}
	}
	for _, path := range []string{"/api/v1/me", "/api/v1/calendar/events", "/api/v1/contacts/books", "/api/v1/notes", "/api/v1/tasks", "/api/v1/directory", "/dav/cal/user", "/dav/card/user"} {
		if !IsCollaborationPath(path) {
			t.Errorf("collaboration path missed: %s", path)
		}
	}
	for _, path := range []string{"/api/v1/calendar-other", "/dav/calendar", "/api/v1/contacts-other", "/api/v1/admin/status"} {
		if IsCollaborationPath(path) {
			t.Errorf("unexpected collaboration path: %s", path)
		}
	}
}

func TestSharedStorageFailureDoesNotCreateLocalTrees(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing-mount")
	unavailable := errors.New("shared storage unavailable")
	s := &Server{ms: mailstore.New(root)}
	s.SetStorageCheck(func() error { return unavailable })
	checks := []func() (string, error){func() (string, error) { return s.filesRoot("user") }, func() (string, error) { return s.fileStateRoot("user", "uploads") }, s.notesRoot, s.calendarAttachRoot}
	for _, check := range checks {
		if _, err := check(); !errors.Is(err, unavailable) {
			t.Fatalf("storage failure lost: %v", err)
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("local shadow tree created: %v", err)
	}
}
