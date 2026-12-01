package notify

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/tayga/tms/internal/pgnotify"
	"github.com/tayga/tms/internal/storage"
)

type Journal struct {
	Store storage.Driver
	Hub   *Hub
}

// PushPayload deliberately excludes private subjects, senders and body text.
func PushPayload(ev Event) string {
	title := "Новое уведомление"
	switch ev.Kind {
	case KindFiles:
		title = "Получены документы"
	case KindMail:
		title = "Новое письмо"
	case KindTask:
		title = "Изменение задачи"
	case KindCalendar:
		title = "Напоминание о событии"
	case "chat":
		title = "Новое сообщение"
	}
	b, _ := json.Marshal(map[string]string{"title": title, "tag": ev.ID, "href": ev.Href})
	return string(b)
}

func (j *Journal) Publish(ctx context.Context, user string, ev Event) error {
	if ev.ID == "" {
		ev.ID = storage.NewID()
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	return j.Store.AppendUserNotification(ctx, user, &storage.UserNotification{EventID: ev.ID, Payload: string(b), CreatedAt: ev.CreatedAt}, PushPayload(ev))
}

// PostgreSQL notifications are wakeups only. Payloads and replay cursors are
// always loaded from the authenticated user's SQL journal, never from NOTIFY.
func (j *Journal) Start(ctx context.Context, dsn string) error {
	if j.Store == nil || j.Hub == nil || dsn == "" {
		return errors.New("notification journal requires store, hub and PostgreSQL")
	}
	var schema string
	if err := j.Store.DB().QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		return err
	}
	listener, err := pgnotify.Start(ctx, dsn, "tayga_notifications", func(event pq.ListenerEventType, _ error) {
		if event == pq.ListenerEventDisconnected || event == pq.ListenerEventReconnected {
			j.Hub.Reset()
		}
	})
	if err != nil {
		return err
	}
	go func() {
		defer listener.Close()
		defer j.Hub.Reset()
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if listener.Ping() != nil {
					j.Hub.Reset()
				}
			case n, ok := <-listener.Notify:
				if !ok {
					return
				}
				if n == nil {
					j.Hub.Reset()
					continue
				}
				parts := strings.Split(n.Extra, "\t")
				if len(parts) == 2 && parts[0] == schema {
					j.Hub.Pulse(parts[1])
				}
			}
		}
	}()
	return nil
}
