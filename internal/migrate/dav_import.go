package migrate

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/tayga/tms/internal/storage"
)

// Each DAV job has one local destination. UID identifies an object across
// source href changes and survives deletion/recreation of the local collection.
func davReceiptKey(kind, uid string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(kind+"\x00"+uid)))
}

func (s *Service) importCalendar(ctx context.Context, j *Job, o *storage.CalendarObject) (bool, error) {
	if err := s.checkImportLease(ctx, j); err != nil {
		return false, err
	}
	if j.LeaseToken == "" {
		_, err := s.store.UpsertCalendarObject(ctx, o)
		return err == nil, err
	}
	return s.store.(*storage.Store).CommitCalDAVImport(ctx, o, j.ID, j.LeaseToken, davReceiptKey(j.Kind, o.UID))
}

func (s *Service) importContact(ctx context.Context, j *Job, o *storage.AddressObject) (bool, error) {
	if err := s.checkImportLease(ctx, j); err != nil {
		return false, err
	}
	if j.LeaseToken == "" {
		_, err := s.store.UpsertAddressObject(ctx, o)
		return err == nil, err
	}
	return s.store.(*storage.Store).CommitCardDAVImport(ctx, o, j.ID, j.LeaseToken, davReceiptKey(j.Kind, o.UID))
}
