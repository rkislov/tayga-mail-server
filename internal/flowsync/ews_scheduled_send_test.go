// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestEWSOutlookDeferredMailDoesNotSendEarly(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms, sender: &mailSubmission{
		store: st, ms: eas.ms,
		submit: func(context.Context, *storage.User, []string, []byte) error {
			return errors.New("scheduled mail must not submit immediately")
		},
	}}
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	property := fmt.Sprintf("<t:ExtendedProperty><t:ExtendedFieldURI PropertyTag='0x3FEF' PropertyType='SystemTime'/><t:Value>%s</t:Value></t:ExtendedProperty>", at.Format(time.RFC3339))
	body := func(disposition, subject string) string {
		return fmt.Sprintf("<m:CreateItem MessageDisposition='%s'><m:Items><t:Message><t:Subject>%s</t:Subject><t:Body BodyType='Text'>Scheduled fixture</t:Body>%s<t:ToRecipients><t:Mailbox><t:EmailAddress>recipient@example.net</t:EmailAddress></t:Mailbox></t:ToRecipients></t:Message></m:Items></m:CreateItem>", disposition, subject, property)
	}
	direct := calendarSOAP(t, h, ctx, u, body("SendAndSaveCopy", "Direct send"))
	if direct.findValue("ResponseCode") != "ErrorNotSupported" {
		t.Fatalf("direct schedule: %s", direct.render())
	}

	draft := calendarSOAP(t, h, ctx, u, body("SaveOnly", "Saved draft"))
	if draft.findValue("ResponseCode") != "NoError" {
		t.Fatalf("draft save: %s", draft.render())
	}
	id := nodeAttr(draft.find("ItemId"), "Id")
	send := calendarSOAP(t, h, ctx, u, fmt.Sprintf("<m:SendItem SaveItemToFolder='true'><m:ItemIds><t:ItemId Id='%s'/></m:ItemIds></m:SendItem>", id))
	if send.findValue("ResponseCode") != "ErrorNotSupported" {
		t.Fatalf("draft schedule: %s", send.render())
	}
	if _, err := st.GetMessageByID(ctx, id); err != nil {
		t.Fatalf("declined submission must preserve the draft: %v", err)
	}
	schedules, err := st.ListScheduledMail(ctx, u.ID)
	if err != nil || len(schedules) != 0 {
		t.Fatalf("declined submission must leave the queue untouched: %+v %v", schedules, err)
	}
}
