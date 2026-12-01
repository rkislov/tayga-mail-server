package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/storage"
)

func TestNotificationJournalAPIReplayAndIsolation(t *testing.T) {
	f := newFileFixture(t)
	h := notify.NewHub()
	j := &notify.Journal{Store: f.s.store, Hub: h}
	f.s.SetNotify(h)
	f.s.SetNotificationJournal(j)
	f.s.SetStorageCheck(func() error { return errors.New("NFS must not be opened by notification API") })
	ctx := context.Background()
	for _, item := range []struct{ user, event string }{{f.users[0], "owned-event"}, {f.users[1], "private-other-event"}} {
		if err := j.Publish(ctx, item.user, notify.Event{ID: item.event, Kind: notify.KindSystem}); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(f.s.MailHandler())
	defer server.Close()
	request, _ := http.NewRequest("GET", server.URL+"/api/v1/notifications", nil)
	request.Header.Set("Authorization", "Bearer "+f.tokens[0])
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var recent struct {
		Events []notify.Event `json:"events"`
	}
	err = json.NewDecoder(response.Body).Decode(&recent)
	response.Body.Close()
	if err != nil || response.StatusCode != 200 || len(recent.Events) != 1 || recent.Events[0].ID != "owned-event" {
		t.Fatalf("scoped SQL history: %+v %v", recent, err)
	}
	streamCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	streamRequest, _ := http.NewRequestWithContext(streamCtx, "GET", server.URL+"/api/v1/notifications/stream?last_event_id=0&access_token="+f.tokens[0], nil)
	stream, err := http.DefaultClient.Do(streamRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	reader := bufio.NewReader(stream.Body)
	cursor := ""
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(line, "id: ") {
			cursor = strings.TrimSpace(strings.TrimPrefix(line, "id: "))
		}
		if strings.Contains(line, `"id":"owned-event"`) {
			break
		}
		if strings.Contains(line, "private-other-event") {
			t.Fatal("cross-user replay")
		}
	}
	if cursor != "1" {
		t.Fatalf("unexpected replay cursor: %s", cursor)
	}
	stream.Body.Close()
	for _, raw := range []string{"-1", "invalid"} {
		r := httptest.NewRequest("GET", "/api/v1/notifications/stream", nil)
		r.Header.Set("Authorization", "Bearer "+f.tokens[0])
		r.Header.Set("Last-Event-ID", raw)
		w := httptest.NewRecorder()
		f.s.MailHandler().ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatalf("invalid cursor %q: %d", raw, w.Code)
		}
	}
}

func TestNotificationJournalSignalsRetentionGap(t *testing.T) {
	f := newFileFixture(t)
	h := notify.NewHub()
	j := &notify.Journal{Store: f.s.store, Hub: h}
	f.s.SetNotify(h)
	f.s.SetNotificationJournal(j)
	for i := range storage.NotificationRetention + 5 {
		if err := j.Publish(context.Background(), f.users[0], notify.Event{ID: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(f.s.MailHandler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/v1/notifications/stream", nil)
	request.Header.Set("Authorization", "Bearer "+f.tokens[0])
	request.Header.Set("Last-Event-ID", "1")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(line, "history_truncated") {
			return
		}
		if strings.Contains(line, "event: notify") {
			t.Fatal("retention gap silently skipped")
		}
	}
}
