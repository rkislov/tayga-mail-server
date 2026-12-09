// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestMailScheduleSendAndCancel(t *testing.T) {
	f := newFileFixture(t)
	ctx := context.Background()
	st := f.s.store.(*storage.Store)
	sendAt := time.Now().Add(time.Hour).UTC().Truncate(time.Millisecond)
	body := func(subject string) string {
		data, err := json.Marshal(map[string]any{
			"to":  []string{"owner@example.com", "outside@example.net"},
			"bcc": []string{"reader@example.com"}, "subject": subject, "text": "Schedule fixture", "send_at": sendAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	schedule := func(subject string) string {
		t.Helper()
		w := f.call(2, "POST", "/api/v1/mail/send", body(subject), 202)
		var data struct {
			ID     string
			Status string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil || data.ID == "" || data.Status != "scheduled" {
			t.Fatalf("scheduled response: %s (%v)", w.Body.String(), err)
		}
		return data.ID
	}
	id, cancel := schedule("Send only after the deadline"), schedule("Cancel this schedule")
	f.call(0, "DELETE", "/api/v1/mail/scheduled/"+cancel, "", 404)
	f.call(2, "DELETE", "/api/v1/mail/scheduled/"+cancel, "", 204)
	if _, err := st.GetScheduledMail(ctx, cancel); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("cancel retained schedule: %v", err)
	}
	if jobs, err := st.ListScheduledMail(ctx, f.users[2]); err != nil || len(jobs) != 1 || jobs[0].ID != id || !jobs[0].SendAt.Equal(sendAt) {
		t.Fatalf("scheduled list: %+v %v", jobs, err)
	}
	if _, err := st.ClaimCalendarDelivery(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("scheduled delivery was claimable early: %v", err)
	}
	if rows, err := st.ListOutbound(ctx, 50); err != nil || len(rows) != 0 {
		t.Fatalf("outbound before due: %+v %v", rows, err)
	}

	if _, err := st.DB().Exec("UPDATE calendar_deliveries SET next_attempt=0 WHERE mail_schedule_id=?", id); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := f.s.drainCalendarDeliveries(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var messageID string
	for _, target := range []struct{ who, folder string }{{f.users[0], "INBOX"}, {f.users[1], "INBOX"}, {f.users[2], "Sent"}} {
		mb, err := st.GetMailbox(ctx, target.who, target.folder)
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := st.ListMessages(ctx, mb.ID)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("%s delivery: %v %d", target.folder, err, len(msgs))
		}
		if messageID == "" {
			messageID = msgs[0].MessageID
		}
		if messageID == "" || msgs[0].MessageID != messageID {
			t.Fatal("message ID changed across copies")
		}
		raw, err := f.s.ms.Read(msgs[0].FilePath)
		if err != nil || strings.Contains(string(raw), "Bcc:") || !strings.Contains(string(raw), "Schedule fixture") {
			t.Fatalf("invalid delivered message for %s: %v", target.folder, err)
		}
	}
	rows, err := st.ListOutbound(ctx, 50)
	if err != nil || len(rows) != 1 || rows[0].EnvelopeTo != "outside@example.net" || rows[0].MessageID != messageID {
		t.Fatalf("outbound handoff: %+v %v", rows, err)
	}
	if jobs, err := st.ListScheduledMail(ctx, f.users[2]); err != nil || len(jobs) != 0 {
		t.Fatalf("completed schedule remained visible: %+v %v", jobs, err)
	}
	var data []byte
	if err := st.DB().QueryRow("SELECT data FROM mail_send_schedules WHERE id=?", id).Scan(&data); err != nil || len(data) != 0 {
		t.Fatalf("completed schedule retained content: %v", err)
	}
}

func TestMailSnoozeReturnAndOwnership(t *testing.T) {
	f := newFileFixture(t)
	ctx := context.Background()
	st := f.s.store.(*storage.Store)
	f.call(2, "POST", "/api/v1/mail/send", `{"to":["owner@example.com"],"subject":"Snooze fixture","text":"Keep unread"}`, 200)
	inbox, err := st.GetMailbox(ctx, f.users[0], "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := st.ListMessages(ctx, inbox.ID)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("inbound fixture: %v %d", err, len(msgs))
	}
	msg := msgs[0]
	path := "/api/v1/mail/messages/" + msg.ID + "/snooze"
	body, err := json.Marshal(map[string]time.Time{"until": time.Now().UTC().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	f.call(0, "POST", path, string(body), 200)
	delayed, err := st.GetMessageByID(ctx, msg.ID)
	if err != nil || delayed.MailboxID == inbox.ID {
		t.Fatalf("snooze failed: %v", err)
	}
	if _, err = st.SnoozedUntil(ctx, f.users[0], msg.ID, delayed.MailboxID); err != nil {
		t.Fatal(err)
	}
	f.call(0, "GET", "/api/v1/mail/messages/"+msg.ID+"?peek=1", "", 200)
	f.call(1, "DELETE", path, "", 404)
	if moved, err := st.WakeDueMail(ctx, 10); err != nil || len(moved) != 0 {
		t.Fatalf("woke early: %+v %v", moved, err)
	}

	if _, err := st.DB().Exec("UPDATE mail_snoozes SET wake_at=0 WHERE message_id=?", msg.ID); err != nil {
		t.Fatal(err)
	}
	if moved, err := st.WakeDueMail(ctx, 10); err != nil || len(moved) != 1 || moved[0].MessageID != msg.ID {
		t.Fatalf("wake: %+v %v", moved, err)
	}
	woken, err := st.GetMessageByID(ctx, msg.ID)
	if err != nil || woken.MailboxID != inbox.ID || woken.FilePath != msg.FilePath || woken.Flags != msg.Flags {
		t.Fatalf("wake changed file/flags or lost folder: %+v %v", woken, err)
	}
	if moved, err := st.WakeDueMail(ctx, 10); err != nil || len(moved) != 0 {
		t.Fatalf("duplicate wake: %+v %v", moved, err)
	}
	f.call(0, "POST", path, string(body), 200)
	f.call(0, "DELETE", path, "", 204)
	woken, err = st.GetMessageByID(ctx, msg.ID)
	if err != nil || woken.MailboxID != inbox.ID {
		t.Fatalf("wake now: %+v %v", woken, err)
	}
}
