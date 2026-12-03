package flowsync

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

type ewsFolderCountsStore struct {
	storage.Driver
	lists, counts, singles, bulk int
}

func (s *ewsFolderCountsStore) ListMessages(ctx context.Context, id string) ([]*storage.Message, error) {
	s.lists++
	return s.Driver.ListMessages(ctx, id)
}
func (s *ewsFolderCountsStore) CountMailboxMessages(ctx context.Context, ids []string) (map[string]storage.MailboxMessageCounts, error) {
	s.counts++
	return s.Driver.(storage.MailboxCountsReader).CountMailboxMessages(ctx, ids)
}
func (s *ewsFolderCountsStore) EWSMailMetadata(ctx context.Context, id string) (string, error) {
	s.singles++
	return s.Driver.EWSMailMetadata(ctx, id)
}
func (s *ewsFolderCountsStore) EWSMailboxMetadata(ctx context.Context, id string) (map[string]string, error) {
	s.bulk++
	return s.Driver.EWSMailboxMetadata(ctx, id)
}

// Reproduce the old notification metadata reads for a byte-for-byte digest
// comparison. This adapter also hides the aggregate capability in FindFolder.
type ewsLegacyFolderReads struct{ storage.Driver }

func (s ewsLegacyFolderReads) EWSMailboxMetadata(ctx context.Context, id string) (map[string]string, error) {
	items, e := s.Driver.ListMessages(ctx, id)
	if e != nil {
		return nil, e
	}
	m := map[string]string{}
	for _, v := range items {
		data, e := s.Driver.EWSMailMetadata(ctx, v.ID)
		if e != nil {
			return nil, e
		}
		m[v.ID] = data
	}
	return m, nil
}

func TestEWSFolderCountsAndNotificationMetadataRemainEquivalent(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	inbox, e := st.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if e != nil {
		t.Fatal(e)
	}
	bob, e := st.CreateUser(ctx, &storage.User{TenantID: u.TenantID, DomainID: u.DomainID, Email: "bob@example.com", LocalPart: "bob", Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	shared, e := st.EnsureMailbox(ctx, bob.ID, "Team", "")
	if e != nil {
		t.Fatal(e)
	}
	secret, e := st.EnsureMailbox(ctx, bob.ID, "Secret", "")
	if e != nil {
		t.Fatal(e)
	}
	if e = st.SetMailboxACL(ctx, shared.ID, u.ID, "lr"); e != nil {
		t.Fatal(e)
	}
	var sharedID, secretID string
	for _, box := range []*storage.Mailbox{inbox, shared, secret} {
		for i := 0; i < 6; i++ {
			m, e := st.InsertMessage(ctx, &storage.Message{MailboxID: box.ID, UID: int64(i + 1), Flags: []string{"", `\Seen`, `\SeenExtra`}[i%3], FilePath: "missing-mime", Subject: "Indexed"})
			if e != nil {
				t.Fatal(e)
			}
			if box.ID == shared.ID {
				sharedID = m.ID
			}
			if box.ID == secret.ID {
				secretID = m.ID
			}
			if i == 0 {
				if e = st.UpdateEWSMailMetadata(ctx, m.ID, `\Flagged`, `{"importance":2}`); e != nil {
					t.Fatal(e)
				}
			}
			if i == 1 {
				if _, e = st.DB().Exec(`INSERT INTO ews_mail_metadata(message_id,data) VALUES(?,?)`, m.ID, ""); e != nil {
					t.Fatal(e)
				}
			}
		}
	}
	spy := &ewsFolderCountsStore{Driver: st}
	fast := &ewsHandler{store: spy, ms: eas.ms}
	legacy := &ewsHandler{store: ewsLegacyFolderReads{st}, ms: eas.ms}
	want, e := legacy.findFolder(ctx, u)
	if e != nil {
		t.Fatal(e)
	}
	got, e := fast.findFolder(ctx, u)
	if e != nil {
		t.Fatal(e)
	}
	if got != want {
		t.Fatalf("folder XML changed:\n%s\n%s", got, want)
	}
	if spy.lists != 0 || spy.counts != 1 {
		t.Fatalf("folder listing loaded message rows: %+v", spy)
	}
	sub := &ewsSubscription{all: true}
	wantSnapshot, e := legacy.notificationSnapshot(ctx, u, sub)
	if e != nil {
		t.Fatal(e)
	}
	gotSnapshot, e := fast.notificationSnapshot(ctx, u, sub)
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(gotSnapshot, wantSnapshot) {
		t.Fatal("notification hashes, defaults or folder state changed")
	}
	if spy.singles != 0 || spy.bulk != 2 {
		t.Fatalf("per-message metadata SQL: single=%d bulk=%d", spy.singles, spy.bulk)
	}
	if _, ok := gotSnapshot[sharedID]; !ok {
		t.Fatal("authorized shared mail missing")
	}
	if _, ok := gotSnapshot[secretID]; ok {
		t.Fatal("private mailbox leaked")
	}
	if e = st.DeleteMailboxACL(ctx, shared.ID, u.ID); e != nil {
		t.Fatal(e)
	}
	got, e = fast.findFolder(ctx, u)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(got, shared.ID) {
		t.Fatal("revoked folder remained visible")
	}
	gotSnapshot, e = fast.notificationSnapshot(ctx, u, sub)
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := gotSnapshot[sharedID]; ok {
		t.Fatal("revoked messages remained visible")
	}
}
