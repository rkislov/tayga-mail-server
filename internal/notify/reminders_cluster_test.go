package notify

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

type reminderGate bool

func (g reminderGate) AllowWrite(context.Context, string) error {
	if !g {
		return errors.New("foreign owner")
	}
	return nil
}

func TestReminderOwnershipAndRestartDeduplication(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			st, _, user := journalFixture(t, driver)
			ctx := context.Background()
			cal, err := st.EnsureCalendar(ctx, user, "default", "Calendar")
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now().UTC().Add(5 * time.Minute)
			end := start.Add(time.Hour)
			_, err = st.UpsertCalendarObject(ctx, &storage.CalendarObject{CalendarID: cal.ID, UID: "reminder", HrefName: "reminder.ics", ETag: "etag", Component: "VEVENT", DTStart: &start, DTEnd: &end, Data: "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:reminder\r\nSUMMARY:Reminder\r\nDTSTART:" + start.Format("20060102T150405Z") + "\r\nDTEND:" + end.Format("20060102T150405Z") + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"})
			if err != nil {
				t.Fatal(err)
			}
			makeLoop := func(allowed bool) *ReminderLoop {
				hub := NewHub()
				journal := &Journal{Store: st, Hub: hub}
				hub.SetSink(func(user string, event Event) error { return journal.Publish(ctx, user, event) })
				hub.Subscribe(user)
				return &ReminderLoop{Store: st, Hub: hub, Writers: reminderGate(allowed), Lead: 15 * time.Minute, fired: map[string]time.Time{}}
			}
			makeLoop(false).tick(ctx)
			rows, err := st.ListUserNotifications(ctx, user, 0, 10)
			if err != nil || len(rows) != 0 {
				t.Fatalf("foreign reminder: %+v %v", rows, err)
			}
			makeLoop(true).tick(ctx)
			makeLoop(true).tick(ctx)
			rows, err = st.ListUserNotifications(ctx, user, 0, 10)
			if err != nil || len(rows) != 1 {
				t.Fatalf("reminder repeated on restart: %+v %v", rows, err)
			}
		})
	}
}
