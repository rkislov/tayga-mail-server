// SPDX-License-Identifier: Apache-2.0
package storage

import "testing"

func TestMatchMailboxMessageBodies(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	inbox, err := f.s.EnsureMailbox(ctx, f.user.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	sent, err := f.s.EnsureMailbox(ctx, f.user.ID, "Sent", "")
	if err != nil {
		t.Fatal(err)
	}
	var wanted []string
	for _, row := range []struct {
		box, subject, body string
		match              bool
	}{
		{inbox.ID, "", "The budget was approved yesterday", true},
		{inbox.ID, "", "The budget was approved today", true},
		{inbox.ID, "budget was approved", "No result", false},
		{inbox.ID, "", "The budget was finally approved", false},
		{sent.ID, "", "The budget was approved", false},
	} {
		message, err := f.s.InsertMessage(ctx, &Message{MailboxID: row.box, Subject: row.subject})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.s.UpsertMessageSearch(ctx, message.ID, row.subject, "", "", row.body); err != nil {
			t.Fatal(err)
		}
		if row.match {
			wanted = append(wanted, message.ID)
		}
	}
	matches, err := f.s.MatchMailboxMessageBodies(ctx, inbox.ID, "budget was approved")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != len(wanted) {
		t.Fatal(matches)
	}
	for _, id := range wanted {
		if _, ok := matches[id]; !ok {
			t.Fatal("missing body match", id)
		}
	}
}
