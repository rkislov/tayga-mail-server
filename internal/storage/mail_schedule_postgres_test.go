// SPDX-License-Identifier: Apache-2.0
package storage_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestMailSchedulesPostgres(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, "mail schedules")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := st.CreateDomain(ctx, tenant.ID, "schedules.example")
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "owner@schedules.example", LocalPart: "owner", AuthSource: "local", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("Subject: timed mail\r\n\r\nfixture")
	id, err := st.QueueScheduledMail(ctx, storage.ScheduledMail{UserID: user.ID, Sender: user.Email, SenderUserID: user.ID, SenderMode: "send_as", MessageID: "<fixture@schedules.example>", SendAt: time.Now().UTC().Add(time.Hour)},
		[]storage.ScheduledMailTarget{{Address: "remote@example.net", Mailbox: "INBOX"}}, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimCalendarDelivery(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claimed before due: %v", err)
	}
	db := st.(*storage.Store).DB()
	if _, err := db.Exec("UPDATE calendar_deliveries SET next_attempt=0 WHERE mail_schedule_id=$1", id); err != nil {
		t.Fatal(err)
	}
	job, err := st.ClaimCalendarDelivery(ctx)
	if err != nil || job.MailScheduleID != id || string(job.Data) != string(raw) {
		t.Fatalf("claim: %+v %v", job, err)
	}
	if err = st.CancelScheduledMail(ctx, user.ID, id); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("cancel raced a lease: %v", err)
	}
	if err = st.CommitCalendarDelivery(ctx, job, nil); err != nil {
		t.Fatal(err)
	}
	if err = st.CompleteCalendarDelivery(ctx, job); err != nil {
		t.Fatal(err)
	}

	inbox, err := st.EnsureMailbox(ctx, user.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	folder, err := st.EnsureMailbox(ctx, user.ID, storage.SnoozedMailbox, "")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := st.InsertMessage(ctx, &storage.Message{MailboxID: inbox.ID, FilePath: "fixture.eml", InternalDate: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.SnoozeMail(ctx, user.ID, msg.ID, folder.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("UPDATE mail_snoozes SET wake_at=0 WHERE message_id=$1", msg.ID); err != nil {
		t.Fatal(err)
	}
	moved, err := st.WakeDueMail(ctx, 10)
	if err != nil || len(moved) != 1 || moved[0].MessageID != msg.ID {
		t.Fatalf("wake: %+v %v", moved, err)
	}
	m, err := st.GetMessageByID(ctx, msg.ID)
	if err != nil || m.MailboxID != inbox.ID || m.FilePath != msg.FilePath {
		t.Fatalf("restored message: %+v %v", m, err)
	}
}
