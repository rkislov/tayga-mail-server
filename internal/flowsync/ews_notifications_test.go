// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	response, err = h.streamingEventsEWS(ctx, &other, get, false, nil)
	if err != nil || extractTag(response, "ResponseCode") != "ErrorSubscriptionNotFound" {
		t.Fatalf("cross-user subscription: %s %v", response, err)
	}
	card, err := st.UpsertAddressObject(ctx, &storage.AddressObject{AddressBookID: ab, UID: "notification", HrefName: "notification.vcf", Data: "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Notification\r\nEND:VCARD\r\n"})
	if err != nil {
		t.Fatal(err)
	}
	response, err = h.streamingEventsEWS(ctx, u, get, false, nil)
	if err != nil || !strings.Contains(response, "CreatedEvent") || !strings.Contains(response, card.ID) {
		t.Fatalf("new contact notification: %s %v", response, err)
	}
	requireXML(t, response)
	if strings.Contains(response, `<m:ConnectionStatus>Closed</m:ConnectionStatus>`) {
		t.Fatal("event response contains a stream closure")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = h.streamingEventsEWS(cancelled, u, get, false, nil); err == nil {
		t.Fatal("ignored cancellation or replayed already delivered events")
	}
	if got, err := h.unsubscribeEWS(ctx, &other, `<SubscriptionId>`+id+`</SubscriptionId>`); err != nil || !strings.Contains(got, "ErrorInvalidSubscription") {
		t.Fatal("foreign unsubscribe accepted")
	}
	if got, err := h.unsubscribeEWS(ctx, u, `<SubscriptionId>`+id+`</SubscriptionId>`); err != nil || !strings.Contains(got, "NoError") {
		t.Fatal(got)
	}
	response, _ = h.streamingEventsEWS(ctx, u, get, false, nil)
	if extractTag(response, "ResponseCode") != "ErrorSubscriptionNotFound" {
		t.Fatal("unsubscribed ID remains valid")
	}
	closed, err := parseProtocolXML([]byte(response))
	if err != nil {
		t.Fatal(err)
	}
	subscription := closed.find("ErrorSubscriptionIds").child("SubscriptionId")
	if subscription == nil || subscription.Name.Space != "http://schemas.microsoft.com/exchange/services/2006/messages" || subscription.Text != id || closed.find("ConnectionStatus") != nil {
		t.Fatal("invalid subscription response must identify the failed ID before the stream closes")
	}
	req := httptest.NewRequest("POST", "/EWS/Exchange.asmx", strings.NewReader(soapEnvelope(get))).WithContext(withUser(ctx, u))
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	parts := strings.Split(out.Body.String(), `<?xml version="1.0" encoding="utf-8"?>`)
	if len(parts) != 2 || !out.Flushed || out.Code != 200 ||
		extractTag(parts[1], "ResponseCode") != "ErrorSubscriptionNotFound" || extractTag(parts[1], "ConnectionStatus") != "" {
		t.Fatalf("subscription error must terminate the stream on its own: %s", out.Body.String())
	}
}

func TestEWSStreamingResubscribeAndRefreshUnreadCount(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	trash, err := st.EnsureMailbox(ctx, u.ID, "Trash", "")
	if err != nil {
		t.Fatal(err)
	}
	item, err := st.InsertMessage(ctx, &storage.Message{MailboxID: trash.ID, FilePath: "unused", Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	get := func(ids string) string {
		return `<GetStreamingEvents><SubscriptionIds>` + ids + `</SubscriptionIds><ConnectionTimeout>1</ConnectionTimeout></GetStreamingEvents>`
	}
	res, err := h.streamingEventsEWS(ctx, u, get("<SubscriptionId>old-1</SubscriptionId><SubscriptionId>old-2</SubscriptionId>"), false, nil)
	if err != nil || extractTag(res, "ResponseCode") != "ErrorSubscriptionNotFound" || !strings.Contains(res, "<m:SubscriptionId>old-1</m:SubscriptionId><m:SubscriptionId>old-2</m:SubscriptionId>") {
		t.Fatalf("recoverable error must identify both stale IDs: %s %v", res, err)
	}
	request := `<Subscribe><StreamingSubscriptionRequest><FolderIds><DistinguishedFolderId Id="deleteditems"/></FolderIds><EventTypes><EventType>ModifiedEvent</EventType></EventTypes></StreamingSubscriptionRequest></Subscribe>`
	res, err = h.subscribeEWS(ctx, u, request)
	id := extractTag(res, "SubscriptionId")
	if err != nil || extractTag(res, "ResponseCode") != "NoError" || id == "" {
		t.Fatalf("subscribe after stale response: %s %v", res, err)
	}
	if err = st.UpdateMessageFlags(ctx, item.ID, `\Seen`); err != nil {
		t.Fatal(err)
	}
	folder, err := h.getFolder(ctx, u, `<GetFolder><FolderIds><DistinguishedFolderId Id="deleteditems"/></FolderIds></GetFolder>`)
	if err != nil || extractTag(folder, "DistinguishedFolderId") != "deleteditems" || extractTag(folder, "UnreadCount") != "0" {
		t.Fatalf("Deleted Items properties: %s %v", folder, err)
	}
	res, err = h.streamingEventsEWS(ctx, u, get("<SubscriptionId>"+id+"</SubscriptionId>"), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseProtocolXML([]byte(res))
	if err != nil {
		t.Fatal(err)
	}
	notification := doc.find("Notification")
	if notification == nil {
		t.Fatalf("missing notification for Deleted Items: %s", res)
	}
	for _, event := range notification.Children {
		if event.Name.Local == "ModifiedEvent" && nodeAttr(event.child("FolderId"), "Id") == trash.ID && event.value("UnreadCount") == "0" {
			return
		}
	}
	t.Fatalf("missing zero unread count for Deleted Items: %s", res)
}

type outlookRecoverySnapshotStore struct {
	storage.Driver
	baseline chan struct{}
}

func (s outlookRecoverySnapshotStore) EWSMailboxMetadata(ctx context.Context, id string) (map[string]string, error) {
	result, err := s.Driver.EWSMailboxMetadata(ctx, id)
	select {
	case s.baseline <- struct{}{}:
	default:
	}
	return result, err
}

func TestOutlookRestoresMissingStreamForItsInbox(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	inbox, err := st.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := st.EnsureMailbox(ctx, u.ID, "Archive", "")
	if err != nil {
		t.Fatal(err)
	}
	old, err := st.InsertMessage(ctx, &storage.Message{MailboxID: inbox.ID, FilePath: "existing", Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	stale := storage.NewID()
	get := `<GetStreamingEvents><SubscriptionIds><SubscriptionId>` + stale + `</SubscriptionId></SubscriptionIds><ConnectionTimeout>1</ConnectionTimeout></GetStreamingEvents>`
	baseline := make(chan struct{}, 1)
	h := &ewsHandler{store: outlookRecoverySnapshotStore{st, baseline}, ms: eas.ms, outlookRecoveryMailboxes: []string{u.Email}}
	request := func(agent string) *http.Request {
		req := httptest.NewRequest("POST", "/EWS/Exchange.asmx", strings.NewReader(soapEnvelope(get))).WithContext(withUser(ctx, u))
		req.Header.Set("User-Agent", agent)
		return req
	}
	out := httptest.NewRecorder()
	h.ServeHTTP(out, request("OtherEWSClient/1.0"))
	if extractTag(out.Body.String(), "ResponseCode") != "ErrorSubscriptionNotFound" {
		t.Fatal("enabled mailbox recovered a stream for a different client")
	}
	waitCtx, cancel := context.WithTimeout(withUser(ctx, u), 10*time.Second)
	defer cancel()
	req := request("MacOutlook/16.115.26112915").WithContext(waitCtx)
	out = httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(out, req)
	}()
	select {
	case <-baseline:
	case <-done:
		t.Fatalf("recovery closed the stream: %s", out.Body.String())
	case <-waitCtx.Done():
		t.Fatal("recovery did not enumerate the Inbox")
	}
	outside, err := st.InsertMessage(ctx, &storage.Message{MailboxID: archive.ID, FilePath: "unrelated", Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := st.InsertMessage(ctx, &storage.Message{MailboxID: inbox.ID, FilePath: "new", Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-waitCtx.Done():
		t.Fatal("recovered stream did not deliver the message")
	}
	const endOfEnvelope = "</soap11:Body></Envelope>"
	frames := strings.Split(out.Body.String(), endOfEnvelope)
	if len(frames) != 4 || !out.Flushed || strings.Count(out.Body.String(), "<?xml") != 1 ||
		extractTag(frames[0], "ConnectionStatus") != "OK" || extractTag(frames[2], "ConnectionStatus") != "Closed" {
		t.Fatalf("recovered stream did not deliver an opening, event and closure: %s", out.Body.String())
	}
	doc, err := parseProtocolXML([]byte(frames[1] + endOfEnvelope))
	if err != nil {
		t.Fatal(err)
	}
	event := doc.find("NewMailEvent")
	if event == nil || nodeAttr(event.child("ItemId"), "Id") != fresh.ID || nodeAttr(event.child("ItemId"), "ChangeKey") != digest(fresh.ID+fresh.Flags+"{}") ||
		nodeAttr(event.child("ParentFolderId"), "ChangeKey") != "0" || extractTag(out.Body.String(), "SubscriptionId") != stale ||
		strings.Contains(out.Body.String(), outside.ID) || strings.Contains(out.Body.String(), old.ID) {
		t.Fatalf("recovered stream lost its ID or reported mail outside the new Inbox delivery: %s", out.Body.String())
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
