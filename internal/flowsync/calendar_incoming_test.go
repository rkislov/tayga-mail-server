// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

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
