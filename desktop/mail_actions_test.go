package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
)

func TestMailMenuScope(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	d := &desk{c: &client{}}
	in, junk, trash := mailbox{ID: "i", Role: "inbox"}, mailbox{ID: "j", Role: "junk"}, mailbox{ID: "t", Role: "trash"}
	m := message{ID: "m", Flags: `\Seen \fLaGged`, Seen: true, From: "Anna <anna@desktop.test>", ReplyAllTo: []string{"anna@desktop.test"}, ReplyAllCC: []string{"boris@desktop.test"}, Text: "Текст"}
	labels := func(b mailbox) string {
		var labels []string
		for _, item := range d.mailItems(m, b, []mailbox{in, junk, trash}, func() { t.Fatal("opened while building") }, nil) {
			labels = append(labels, item.Label)
		}
		return strings.Join(labels, "|")
	}
	s := labels(in)
	for _, expected := range []string{"Ответить всем", "Снять флажок", "Пометить непрочитанным", "Переместить в спам", "Правило для отправителя", "Отложить", "Архивировать", "Переместить в папку"} {
		if !strings.Contains(s, expected) {
			t.Fatal(s)
		}
	}
	if !strings.Contains(labels(junk), "Не спам") || strings.Contains(labels(junk), "Переместить в спам") || strings.Contains(labels(trash), "В корзину") || strings.Contains(labels(mailbox{Shared: true}), "спам") {
		t.Fatal("wrong mailbox actions")
	}
	if messageDraft(m, "all").To != "anna@desktop.test, boris@desktop.test" || messageDraft(m, "forward").To != "" || !strings.Contains(messageDraft(m, "forward").Text, m.Text) {
		t.Fatal("draft")
	}
	d.c.offline = true
	if strings.Contains(labels(in), "Ответить") || strings.Contains(labels(in), "Переместить") {
		t.Fatal("offline changes")
	}
}

func TestEventDetails(t *testing.T) {
	start := time.Date(2026, 12, 16, 12, 0, 0, 0, time.FixedZone("MSK", 10800))
	day, clock := eventSchedule(calEvent{Start: start, End: start.Add(time.Hour)})
	if day != "Среда, 16 декабря 2026" || !strings.Contains(clock, "UTC+03:00") || !strings.Contains(clock, "13:00") {
		t.Fatal(day, clock)
	}
	day, clock = eventSchedule(calEvent{Start: midnight(start), End: midnight(start).AddDate(0, 0, 2), AllDay: true})
	if strings.Contains(day, "18 декабря") || !strings.Contains(day, "17 декабря") || clock != "Весь день" {
		t.Fatal(day, clock)
	}
	if attendeeStatus("accepted") != "Принято" || attendeeStatus("NEEDS-ACTION") != "Нет ответа" {
		t.Fatal("status")
	}
}

func TestLocalMailActions(t *testing.T) {
	if os.Getenv("TAYGA_DESKTOP_MAIL_FIXTURE") != "1" {
		t.Skip("requires isolated mail fixture")
	}
	c := newClient(t.Context(), testVault(t), account{Origin: "http://127.0.0.1:38962"})
	if _, e := c.login("anna@desktop.test", "demo-local-only", "", ""); e != nil {
		t.Fatal(e)
	}
	if _, e := c.verify(); e != nil {
		t.Fatal(e)
	}
	find := func(role string) (mailbox, message) {
		t.Helper()
		var boxes folderIndex
		if err := c.get(api+"mail/mailboxes", &boxes); err != nil {
			t.Fatal(err)
		}
		for _, b := range boxes.Mailboxes {
			if b.Role != role && b.Name != role {
				continue
			}
			var data inbox
			if err := c.get(api+"mail/mailboxes/"+recordPath(b.ID)+"/messages?limit=30&offset=0", &data); err != nil {
				t.Fatal(err)
			}
			for _, m := range data.Messages {
				if m.Subject == "Action test" {
					return b, m
				}
			}
		}
		t.Fatal("missing test message", role)
		return mailbox{}, message{}
	}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	in, m := find("inbox")
	check(c.mailAction(m, in, "read"))
	_, m = find("inbox")
	if !m.Seen {
		t.Fatal("not seen")
	}
	check(c.mailAction(m, in, "unread"))
	path := mailMessages + recordPath(m.ID)
	check(c.call("PATCH", path, map[string]bool{"flagged": true}, nil))
	_, m = find("inbox")
	if m.Seen || !m.flagged() {
		t.Fatal("flags", m.Flags)
	}
	check(c.mailAction(m, in, "spam"))
	_, m = find("junk")
	if err := c.mailAction(m, in, "delete"); err == nil {
		t.Fatal("stale source accepted")
	}
	check(c.moveTo(path, in))
	_, m = find("inbox")
	check(c.call("POST", path+"/snooze", map[string]time.Time{"until": time.Now().UTC().Add(time.Hour)}, nil))
	find("Scheduled")
	check(c.call("DELETE", path+"/snooze", nil, nil))
	_, m = find("inbox")
	check(c.mailAction(m, in, "archive"))
	archive, m := find("archive")
	check(c.mailAction(m, archive, "delete"))
	trash, m := find("trash")
	if err := c.mailAction(m, trash, "delete"); err == nil {
		t.Fatal("permanent delete")
	}
	find("trash")
}
