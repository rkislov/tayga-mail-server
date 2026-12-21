// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestExternalExchangeMeetingResponse(t *testing.T) {
	for _, fixture := range []string{"external-exchange.eml", "external-tnef.eml"} {
		t.Run(fixture, func(t *testing.T) { checkExternalExchangeResponse(t, fixture) })
	}
}
func checkExternalExchangeResponse(t *testing.T, fixture string) {
	ctx, st, u, h, _, _ := syncFixture(t)
	raw, err := os.ReadFile("../calutil/testdata/" + fixture)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.ImportCalendarMail(ctx, u.ID, raw); err != nil || !ok {
		t.Fatal(ok, err)
	}
	content, err := parseMessageContent(raw)
	if err != nil {
		t.Fatal(err)
	}
	xml := easMeetingMail(ctx, content, u.Email)
	if !strings.Contains(xml, "IPM.Schedule.Meeting.Request") || !strings.Contains(xml, "2026-12-24T07:00:00.000Z") {
		t.Fatal(xml)
	}
	msg := composeSource(t, ctx, h, u, raw)
	inv, obj, err := h.meetingResponseTarget(ctx, u, msg.MailboxID, msg.ID, "16.1")
	if err != nil || inv == nil || obj == nil || inv.CalendarObjectID != obj.ID || obj.DTStart.UTC().Hour() != 7 {
		t.Fatal("unexpected response target", err)
	}
	if _, err := st.RespondCalendarInvite(ctx, u.ID, inv.ID, "TENTATIVE", obj.ETag, true, ""); err != nil {
		t.Fatal(err)
	}
	job, err := st.ClaimCalendarDelivery(ctx)
	if err != nil || job.Recipient != "organizer@outside.example" || !bytes.Contains(job.Data, []byte("method=REPLY")) {
		t.Fatal("reply not queued for external organizer", err)
	}
}

func TestExternalInviteMeetingResponse(t *testing.T) {
	ctx, st, u, h, _, _ := syncFixture(t)
	raw, err := os.ReadFile("../calutil/testdata/external-request.eml")
	if err != nil {
		t.Fatal(err)
	}
	if ok, e := st.ImportCalendarMail(ctx, u.ID, raw); !ok || e != nil {
		t.Fatalf("import: %v %v", ok, e)
	}
	verify := func(raw []byte, show, respond bool) {
		t.Helper()
		c, e := parseMessageContent(raw)
		if e != nil {
			t.Fatal(e)
		}
		if (easMeetingMail(ctx, c, u.Email) != "") != show {
			t.Fatal("unexpected meeting envelope")
		}
		msg := composeSource(t, ctx, h, u, raw)
		inv, obj, e := h.meetingResponseTarget(ctx, u, msg.MailboxID, msg.ID, "16.1")
		if respond {
			if e != nil || inv == nil || obj == nil || inv.CalendarObjectID != obj.ID {
				t.Fatalf("resolve: %v", e)
			}
		} else if !errors.Is(e, storage.ErrNotFound) {
			t.Fatalf("unexpected target: %v", e)
		}
	}
	verify(raw, true, true)
	verify(bytes.Replace(raw, []byte("method=REQUEST"), []byte("method=REPLY"), 1), false, false)
	moved := bytes.ReplaceAll(raw, []byte("20261224"), []byte("20261225"))
	moved = bytes.ReplaceAll(moved, []byte("T150000Z"), []byte("T160000Z"))
	if ok, e := st.ImportCalendarMail(ctx, u.ID, moved); !ok || e != nil {
		t.Fatalf("move: %v %v", ok, e)
	}
	verify(raw, true, false)
	verify(moved, true, true)
}
