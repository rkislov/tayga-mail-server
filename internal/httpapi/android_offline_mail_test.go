package httpapi

import (
	"context"
	"strings"
	"testing"
)

func TestAndroidOfflineMailPeekPreservesUnread(t *testing.T) {
	f := newFileFixture(t)
	ctx := context.Background()
	f.call(2, "POST", "/api/v1/mail/send", `{"to":["owner@example.com"],"subject":"offline","text":"body"}`, 200)
	box, err := f.s.store.GetMailbox(ctx, f.users[0], "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	messages, err := f.s.store.ListMessages(ctx, box.ID)
	if err != nil || len(messages) != 1 {
		t.Fatalf("expected one message, got %d: %v", len(messages), err)
	}
	id := messages[0].ID
	assertSeen := func(want bool) {
		t.Helper()
		message, err := f.s.store.GetMessageByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.ToUpper(message.Flags), `\SEEN`); got != want {
			t.Fatalf("seen=%t, want %t", got, want)
		}
	}
	path := "/api/v1/mail/messages/" + id
	assertSeen(false)
	f.call(0, "GET", path+"?peek=1", "", 200)
	assertSeen(false)
	f.call(0, "GET", path, "", 200)
	assertSeen(true)
}
