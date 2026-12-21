// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestExternalInviteMailImport(t *testing.T) {
	for _, source := range []string{"external-request.eml", "external-exchange.eml", "external-tnef.eml"} {
		t.Run(source, func(t *testing.T) { testInviteMailImport(t, source) })
	}
}

func testInviteMailImport(t *testing.T, source string) {
	f := newFileFixture(t)
	ctx := context.Background()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sample, err := os.ReadFile("../calutil/testdata/" + source)
	check(err)
	original := strings.ReplaceAll(string(sample), "alice@example.com", "owner@example.com")
	add := func(folder, text string) {
		t.Helper()
		path, err := f.s.ms.EnsureFolder("owner@example.com", folder)
		check(err)
		mb, err := f.s.store.EnsureMailbox(ctx, f.users[0], folder, path)
		check(err)
		rel, size, err := f.s.ms.Deliver("owner@example.com", folder, []byte(text))
		check(err)
		_, err = f.s.store.InsertMessage(ctx, &storage.Message{MailboxID: mb.ID, FilePath: rel, Size: size, InternalDate: time.Now().UTC()})
		check(err)
	}
	add("Archive", original)
	for i := 0; i < 50; i++ {
		add("INBOX", "Subject: ordinary\r\n\r\nHello")
	}
	add("INBOX", original)
	add("Junk", strings.ReplaceAll(original, "UID:", "UID:unwanted-"))
	const endpoint = "/api/v1/calendar/invites/import"
	f.call(-1, "POST", endpoint, "", 401)
	read := func(user int, after string, checked, changed int) string {
		t.Helper()
		w := f.call(user, "POST", endpoint+"?after="+url.QueryEscape(after), "", 200)
		var v struct {
			Checked, Changed, Failed int
			Next                     string
		}
		check(json.Unmarshal(w.Body.Bytes(), &v))
		if v.Checked != checked || v.Changed != changed || v.Failed != 0 {
			t.Fatalf("import got %+v", v)
		}
		return v.Next
	}
	read(1, "", 0, 0)
	for _, changed := range []int{1, 0} {
		next := read(0, "", 50, changed)
		if next == "" || read(0, next, 2, 0) != "" {
			t.Fatal("incorrect page cursor")
		}
	}
	inv, err := f.s.store.ListCalendarInvitesForUser(ctx, f.users[0], false)
	check(err)
	if len(inv) != 1 {
		t.Fatalf("got %d invitations", len(inv))
	}
	inbox, err := f.s.store.ListCalendarSchedulingInbox(ctx, f.users[0])
	check(err)
	if len(inbox) != 1 || !strings.Contains(inbox[0].Data, "METHOD:REQUEST") {
		t.Fatal("expected a single CalDAV scheduling notification")
	}
	w := f.call(0, "GET", "/api/v1/calendar/invites", "", 200)
	if !strings.Contains(w.Body.String(), `"external":true`) {
		t.Fatal("external indicator missing")
	}
	f.call(0, "POST", "/api/v1/calendar/invites/"+inv[0].ID+"/reply", `{"action":"accept"}`, 200)
}
