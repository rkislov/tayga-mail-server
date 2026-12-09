// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestEWSStreamingSubscriptionChangesAndOwnership(t *testing.T) {
	ctx, st, u, eas, _, ab := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	request := `<Subscribe><StreamingSubscriptionRequest SubscribeToAllFolders="true"><EventTypes><EventType>CreatedEvent</EventType><EventType>ModifiedEvent</EventType><EventType>DeletedEvent</EventType></EventTypes></StreamingSubscriptionRequest></Subscribe>`
	response, err := h.subscribeEWS(ctx, u, request)
	if err != nil || !strings.Contains(response, "NoError") {
		t.Fatalf("subscribe: %s %v", response, err)
	}
	requireXML(t, response)
	id := extractTag(response, "SubscriptionId")
	if id == "" {
		t.Fatal("missing subscription ID")
	}
	get := `<GetStreamingEvents><SubscriptionIds><SubscriptionId>` + id + `</SubscriptionId></SubscriptionIds><ConnectionTimeout>1</ConnectionTimeout></GetStreamingEvents>`
	other := *u
	other.ID = "other"
	response, err = h.streamingEventsEWS(ctx, &other, get)
	if err != nil || !strings.Contains(response, "ErrorInvalidSubscription") {
		t.Fatalf("cross-user subscription: %s %v", response, err)
	}
	card, err := st.UpsertAddressObject(ctx, &storage.AddressObject{AddressBookID: ab, UID: "notification", HrefName: "notification.vcf", Data: "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Notification\r\nEND:VCARD\r\n"})
	if err != nil {
		t.Fatal(err)
	}
	response, err = h.streamingEventsEWS(ctx, u, get)
	if err != nil || !strings.Contains(response, "CreatedEvent") || !strings.Contains(response, card.ID) {
		t.Fatalf("new contact notification: %s %v", response, err)
	}
	requireXML(t, response)
	if strings.Contains(response, `<m:ConnectionStatus>Closed</m:ConnectionStatus>`) {
		t.Fatal("event response contains a stream closure")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = h.streamingEventsEWS(cancelled, u, get); err == nil {
		t.Fatal("ignored cancellation or replayed already delivered events")
	}
	if got, err := h.unsubscribeEWS(ctx, &other, `<SubscriptionId>`+id+`</SubscriptionId>`); err != nil || !strings.Contains(got, "ErrorInvalidSubscription") {
		t.Fatal("foreign unsubscribe accepted")
	}
	if got, err := h.unsubscribeEWS(ctx, u, `<SubscriptionId>`+id+`</SubscriptionId>`); err != nil || !strings.Contains(got, "NoError") {
		t.Fatal(got)
	}
	response, _ = h.streamingEventsEWS(ctx, u, get)
	if !strings.Contains(response, "ErrorInvalidSubscription") {
		t.Fatal("unsubscribed ID remains valid")
	}
	closed, err := parseProtocolXML([]byte(response))
	if err != nil {
		t.Fatal(err)
	}
	subscription := closed.find("ErrorSubscriptionIds").child("SubscriptionId")
	if subscription == nil || subscription.Name.Space != ewsTypesNS || subscription.Text != id || closed.find("GetStreamingEventsResponseMessage").value("ConnectionStatus") != "Closed" {
		t.Fatal("invalid subscription response must identify the failed ID and close the stream", err)
	}
}

func TestOutlookNewMailStreamingFrames(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	inbox, err := st.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	sub := `<Subscribe><StreamingSubscriptionRequest SubscribeToAllFolders="true"><EventTypes><EventType>NewMailEvent</EventType><EventType>FreeBusyChangedEvent</EventType></EventTypes></StreamingSubscriptionRequest></Subscribe>`
	res, err := h.subscribeEWS(ctx, u, sub)
	if err != nil || extractTag(res, "ResponseCode") != "NoError" {
		t.Fatalf("subscribe: %s %v", res, err)
	}
	// Drop the first handler before delivery. The original subscription must
	// still deliver the new mail after Tayga starts serving requests again.
	h = &ewsHandler{store: st, ms: eas.ms}
	item, err := st.InsertMessage(ctx, &storage.Message{MailboxID: inbox.ID, FilePath: "unused", Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	get := `<GetStreamingEvents><SubscriptionIds><SubscriptionId>` + extractTag(res, "SubscriptionId") + `</SubscriptionId></SubscriptionIds><ConnectionTimeout>1</ConnectionTimeout></GetStreamingEvents>`
	req := httptest.NewRequest("POST", "/EWS/Exchange.asmx", strings.NewReader(soapEnvelope(get))).WithContext(withUser(ctx, u))
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	parts := strings.Split(out.Body.String(), `<?xml version="1.0" encoding="utf-8"?>`)
	if len(parts) != 3 || !out.Flushed || out.Code != 200 {
		t.Fatalf("invalid stream: %s", out.Body.String())
	}
	first, err := parseProtocolXML([]byte(parts[1]))
	if err != nil || nodeAttr(first.find("NewMailEvent").child("ItemId"), "Id") != item.ID {
		t.Fatalf("invalid event SOAP frame: %s %v", parts[1], err)
	}
	if first.find("ConnectionStatus") != nil || extractTag(parts[2], "ConnectionStatus") != "Closed" {
		t.Fatal("closure must follow the event in a separate frame")
	}
}

func TestEWSNotificationWindowAndMove(t *testing.T) {
	s := &ewsSubscription{Events: map[string]bool{"CreatedEvent": true, "MovedEvent": true, "DeletedEvent": true}, Objects: map[string]ewsNotificationObject{}}
	current := map[string]ewsNotificationObject{}
	for i := 0; i < 60; i++ {
		current[fmt.Sprint(i)] = ewsNotificationObject{Parent: "inbox", Hash: "1"}
	}
	first, _ := notificationChanges(s, current)
	if strings.Count(first, "<t:CreatedEvent>") != 50 {
		t.Fatal("missing event window")
	}
	second, _ := notificationChanges(s, current)
	if strings.Count(second, "<t:CreatedEvent>") != 10 {
		t.Fatal("lost pending events")
	}
	if repeated, dirty := notificationChanges(s, current); repeated != "" || dirty {
		t.Fatal("repeated unchanged events")
	}
	current["1"] = ewsNotificationObject{Parent: "archive", Hash: "1"}
	delete(current, "2")
	changed, _ := notificationChanges(s, current)
	if !strings.Contains(changed, "MovedEvent") || !strings.Contains(changed, `<t:OldParentFolderId Id="inbox"/>`) || !strings.Contains(changed, "DeletedEvent") {
		t.Fatal(changed)
	}
}

func TestEWSHierarchyParentsAndMessageCounts(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	parent, _ := st.EnsureMailbox(ctx, u.ID, "Archive", "")
	child, _ := st.EnsureMailbox(ctx, u.ID, "Archive/2026", "")
	_, err := st.InsertMessage(ctx, &storage.Message{MailboxID: child.ID, UID: 1, FilePath: "unused", Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	response, err := h.getFolder(ctx, u, `<GetFolder><FolderIds><FolderId Id="`+child.ID+`"/></FolderIds></GetFolder>`)
	if err != nil || !strings.Contains(response, `ParentFolderId Id="`+parent.ID+`"`) || !strings.Contains(response, `<t:DisplayName>2026</t:DisplayName>`) || !strings.Contains(response, `<t:TotalCount>1</t:TotalCount>`) || !strings.Contains(response, `<t:UnreadCount>1</t:UnreadCount>`) {
		t.Fatalf("invalid hierarchy: %s %v", response, err)
	}
}
