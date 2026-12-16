// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

// EWS-compatible SOAP endpoint handled by original FlowSync engine.
type ewsHandler struct {
	sender            *mailSubmission
	syncMu            sync.Mutex
	syncLocks         map[ewsSyncLockKey]*ewsSyncLock
	store             storage.Driver
	ms                *mailstore.Store
	publicURL         string
	mattermostEnabled bool

	outlookRecoveryMailboxes []string
}

func (h *ewsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-FlowSync", "Tayga-FlowSync")
	w.Header().Set("X-FlowSync-Engine", "FlowSync/1.0")
	u, ok := userFrom(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Allow", "GET, HEAD, POST")
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		// Outlook for Mac probes the authenticated service with GET before SOAP.
		// A 405 at this point is presented as an account login failure.
		const page = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Tayga FlowSync EWS</title></head><body><h1>Exchange Web Services</h1><p>Tayga FlowSync EWS service is available. Use HTTP POST for supported SOAP operations.</p></body></html>`
		if t := traceRequest(r); t != nil {
			t.Command = "ServiceProbe"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Length", fmt.Sprint(len(page)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, page)
		}
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, readErr := io.ReadAll(io.LimitReader(r.Body, maxEWSAttachmentRequestBytes+1))
	if readErr != nil || len(body) > maxEWSAttachmentRequestBytes {
		http.Error(w, "invalid or oversized request", 400)
		return
	}
	op := detectEWSOp(string(body))
	if op != "CreateAttachment" && len(body) > 8<<20 {
		http.Error(w, "invalid or oversized request", 400)
		return
	}
	doc, xmlErr := parseProtocolXML(body)
	if xmlErr != nil {
		http.Error(w, "invalid XML", 400)
		return
	}
	if culture := strings.TrimSpace(extractTag(string(body), "MailboxCulture")); culture != "" {
		r = r.WithContext(context.WithValue(r.Context(), protocolLanguageKey{}, culture))
	}
	if t := traceRequest(r); t != nil {
		t.Command = boundedLog(op)
		t.Folders = ewsFolderReferences(body)
		if strings.Contains(r.UserAgent(), "MacOutlook/") && (op == "GetItem" || op == "FindItem" || op == "SyncFolderItems") {
			shape := doc.find("ItemShape")
			if mode := shape.value("BaseShape"); mode == "IdOnly" || mode == "Default" || mode == "AllProperties" {
				t.EWSItemProjection = append(t.EWSItemProjection, mode)
			}
			if properties := shape.child("AdditionalProperties"); properties != nil {
				for _, field := range properties.Children {
					if len(t.EWSItemProjection) >= 40 {
						break
					}
					if tag, ok := ewsNumericPropertyTag(nodeAttr(field, "PropertyTag")); ok {
						t.EWSItemProjection = append(t.EWSItemProjection, fmt.Sprintf("0x%04x", tag))
					} else if uri := nodeAttr(field, "FieldURI"); strings.HasPrefix(uri, "item:") || strings.HasPrefix(uri, "message:") {
						t.EWSItemProjection = append(t.EWSItemProjection, boundedLog(uri))
					}
				}
			}
		}
		if ids := doc.find("ItemIds"); ids != nil {
			t.ItemCount = len(ids.Children)
		} else if changes := doc.find("ItemChanges"); op == "UpdateItem" && changes != nil {
			t.ItemCount = len(changes.Children)
		}
		if root := doc.find(op); root != nil {
			switch mode := nodeAttr(root, "DeleteType"); mode {
			case "HardDelete", "SoftDelete", "MoveToDeletedItems":
				t.DeleteMode = mode
			}
		}
	}

	if taygaRequested(string(body), "TaygaICalendar") {
		r = r.WithContext(context.WithValue(r.Context(), rawCalendarContextKey{}, true))
	}
	var soap string
	var err error
	outlookStreamOpened := false
	switch op {
	case "GetUserAvailabilityRequest":
		soap, err = h.availabilityEWS(r.Context(), u, string(body))
	case "GetUserPhoto":
		soap, err = h.getUserPhotoEWS(r.Context(), u, doc.find(op))
	case "GetAppManifests", "InstallApp", "DisableApp", "UninstallApp", "GetAppMarketplaceUrl", "GetClientAccessToken":
		soap, err = h.outlookAppsEWS(r.Context(), u, op, string(body), r.Header.Get("X-EWS-TargetVersion"))
	case "GetDelegate", "AddDelegate", "UpdateDelegate", "RemoveDelegate":
		soap, err = h.delegatesEWS(r.Context(), u, op, string(body))
	case getUserOofSettings + "Request", setUserOofSettings + "Request":
		soap, err = h.vacationEWS(r.Context(), u, op, doc.find(op))
	case "GetInboxRules", "UpdateInboxRules":
		soap, err = h.inboxRulesEWS(r.Context(), u, op, string(body))
	case "ResolveNames", "FindPeople", "GetRoomLists", "GetRooms", "ExpandDL":
		soap, err = h.directoryEWS(r.Context(), u, op, string(body))
	case "Subscribe":
		soap, err = h.subscribeEWS(r.Context(), u, string(body))
	case "Unsubscribe":
		soap, err = h.unsubscribeEWS(r.Context(), u, string(body))
	case "GetStreamingEvents":
		if trace := traceRequest(r); trace != nil && trace.diagnostics != nil {
			defer trace.diagnostics.watchEWS(u.ID)()
		}
		recoverOutlook := strings.HasPrefix(r.UserAgent(), "MacOutlook/") &&
			slices.ContainsFunc(h.outlookRecoveryMailboxes, func(email string) bool { return strings.EqualFold(email, u.Email) })
		var openStream func() error
		if recoverOutlook {
			openStream = func() error {
				w.Header().Set("Content-Type", "text/xml; charset=utf-8")
				w.Header().Set("Cache-Control", "private, no-store")
				w.Header().Set("X-Accel-Buffering", "no")
				w.Header().Set("X-NoBuffering", "1")
				w.WriteHeader(http.StatusOK)
				outlookStreamOpened = true
				frame := ewsNotificationSuccess(op, `<m:ConnectionStatus>OK</m:ConnectionStatus>`)
				if _, err := io.WriteString(w, outlookEWSStreamEnvelope(frame, true)); err != nil {
					return err
				}
				return http.NewResponseController(w).Flush()
			}
		}
		soap, err = h.streamingEventsEWS(r.Context(), u, string(body), recoverOutlook, openStream)
	case "FindItem":
		soap, err = h.findItem(r.Context(), u, string(body))
	case "GetAttachment":
		soap, err = h.getAttachment(r.Context(), u, string(body))
	case "CreateAttachment":
		soap, err = h.createCalendarAttachment(r.Context(), u, string(body))
	case "DeleteAttachment":
		soap, err = h.deleteCalendarAttachments(r.Context(), u, string(body))
	case "GetItem":
		soap, err = h.batchItems(r.Context(), u, "GetItem", string(body), h.getItem)
	case "SendItem":
		soap, err = h.batchItems(r.Context(), u, "SendItem", string(body), h.sendItem)
	case "CreateItem":
		soap, err = h.createItem(r.Context(), u, string(body))
	case "UpdateItem":
		soap, err = h.batchItems(r.Context(), u, "UpdateItem", string(body), h.updateItem)
	case "MoveItem":
		soap, err = h.batchItems(r.Context(), u, "MoveItem", string(body), h.moveItem)
	case "DeleteItem":
		soap, err = h.deleteEWSItems(r.Context(), u, string(body))
	case "SyncFolderHierarchy":
		soap, err = h.syncEWSHierarchy(r.Context(), u, string(body))
	case "SyncFolderItems":
		soap, err = h.syncEWSItems(r.Context(), u, string(body))
	case "CreateFolder", "UpdateFolder", "DeleteFolder", "EmptyFolder", "MoveFolder":
		soap, err = h.writeEWSFolders(r.Context(), u, op, string(body))
	case "GetFolder":
		soap, err = h.getFolder(r.Context(), u, string(body))
	case "FindFolder":
		soap, err = h.findRequestedFolder(r.Context(), u, string(body))
	default:
		if t := traceRequest(r); t != nil {
			t.Result = "unsupported_operation"
		}
		soap = ewsFault("ErrorInvalidRequest", "FlowSync: unsupported operation "+op)
	}
	if err != nil {
		if t := traceRequest(r); t != nil {
			t.Result = "internal_error"
		}
		soap = ewsFault("ErrorInternalServerError", "FlowSync operation failed")
		if errors.Is(err, errExchangeRecurrence) {
			soap = ewsFault("ErrorCalendarInvalidRecurrence", "Recurrence requires the full iCalendar contract")
		}
	}
	if strings.Contains(soap, "<m:FaultResponse") && op != "" {
		if op == "GetUserAvailabilityRequest" {
			soap = availabilityError(extractTag(soap, "ResponseCode"), extractTag(soap, "MessageText"))
		} else if op == "GetUserPhoto" {
			soap = ewsDirectResponse(op, extractTag(soap, "ResponseCode"), extractTag(soap, "MessageText"), "")
		} else if isEWSVacationOperation(op) {
			soap = ewsVacationResponse(op, extractTag(soap, "ResponseCode"), extractTag(soap, "MessageText"), "")
		} else if isOutlookAppOperation(op) {
			soap = appOperationResponse(op, extractTag(soap, "ResponseCode"), extractTag(soap, "MessageText"), "")
		} else {
			soap = ewsOperationError(op, extractTag(soap, "ResponseCode"), extractTag(soap, "MessageText"))
		}
	}
	if t := traceRequest(r); t != nil {
		t.EWSStreamNewMail = op == "GetStreamingEvents" && strings.Contains(soap, "<t:NewMailEvent>")
		if op == "GetItem" || op == "FindItem" || op == "SyncFolderItems" || op == "ResolveNames" {
			// Batch rendering may drop the t: prefix. Record a count only.
			t.EWSChatLinks = strings.Count(soap, "BusinessHomePage>https://")
		}
		decoder := xml.NewDecoder(strings.NewReader(soap))
		for {
			token, e := decoder.Token()
			if e != nil {
				break
			}
			if start, ok := token.(xml.StartElement); ok && start.Name.Local == "ResponseCode" {
				var code string
				if decoder.DecodeElement(&code, &start) == nil {
					if code != "NoError" {
						t.Result = boundedLog(code)
						break
					}
					// One GetItem request has one response code, before its
					// payload. Logging must not decode a large MIME body again.
					if op == "GetItem" && t.ItemCount == 1 {
						break
					}
				}
			}
		}
	}
	if outlookStreamOpened {
		if _, writeErr := io.WriteString(w, outlookEWSStreamEnvelope(soap, false)); writeErr != nil {
			return
		}
		if strings.Contains(soap, "<m:Notifications>") && http.NewResponseController(w).Flush() == nil {
			frame := ewsNotificationSuccess(op, `<m:ConnectionStatus>Closed</m:ConnectionStatus>`)
			_, _ = io.WriteString(w, outlookEWSStreamEnvelope(frame, false))
		}
		return
	}
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, writeErr := io.WriteString(w, soapEnvelope(soap))
	if op == "GetStreamingEvents" && writeErr == nil &&
		(strings.Contains(soap, "<m:Notifications>") || strings.Contains(soap, "<m:ErrorSubscriptionIds>")) {
		// Failed subscriptions are a terminal error. Following one with a
		// successful Closed frame can make a client reopen the obsolete ID.
		if err := http.NewResponseController(w).Flush(); err == nil && strings.Contains(soap, "<m:Notifications>") {
			_, _ = io.WriteString(w, soapEnvelope(ewsNotificationSuccess(op, `<m:ConnectionStatus>Closed</m:ConnectionStatus>`)))
		}
	}
}

func (h *ewsHandler) findFolder(ctx context.Context, u *storage.User) (string, error) {
	return h.findFolderTree(ctx, u, false)
}

func (h *ewsHandler) findFolderTree(ctx context.Context, u *storage.User, includeSystem bool) (string, error) {
	if includeSystem {
		if _, err := h.recoveryMailbox(ctx, u); err != nil {
			return "", err
		}
	}
	if err := h.store.EnsureDAVDefaults(ctx, u.ID); err != nil {
		return "", err
	}
	if err := h.ensureStandardMailFolders(ctx, u); err != nil {
		return "", err
	}
	mbs, err := h.store.ListMailboxes(ctx, u.ID)
	if err != nil {
		return "", err
	}
	cals, err := h.store.ListCalendars(ctx, u.ID)
	if err != nil {
		return "", err
	}
	sharedMail, err := h.store.ListSharedMailboxes(ctx, u.ID)
	if err != nil {
		return "", err
	}
	mbs = slices.DeleteFunc(mbs, func(mb *storage.Mailbox) bool {
		return !includeSystem && isEWSRecoveryFolder(mb.Name)
	})
	sharedMail = slices.DeleteFunc(sharedMail, func(mb *storage.Mailbox) bool {
		return isEWSRecoveryFolder(mb.Name)
	})
	mbs = append(mbs, sharedMail...)
	sharedCalendars, err := h.store.ListSharedCalendars(ctx, u.ID)
	if err != nil {
		return "", err
	}
	for _, cal := range sharedCalendars {
		if cal.Name != "personal" {
			if _, e := h.ewsCalendar(ctx, u.ID, cal.ID, false); e == nil {
				cals = append(cals, cal)
			}
		}
	}
	abs, err := h.store.ListAddressBooks(ctx, u.ID)
	if err != nil {
		return "", err
	}
	_ = h.store.EnsureNoteDefaults(ctx, u.ID)
	nfs, err := h.store.ListNoteFoldersForUser(ctx, u.ID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(`<m:FindFolderResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types">`)
	b.WriteString(`<m:ResponseMessages><m:FindFolderResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:RootFolder IncludesLastItemInRange="true"><t:Folders>`)
	owners := map[string]bool{}
	for _, mb := range sharedMail {
		owners[mb.UserID] = true
	}
	for _, cal := range sharedCalendars {
		if cal.Name != "personal" {
			owners[cal.UserID] = true
		}
	}
	ipmChildren := 0
	for ownerID := range owners {
		if ownerID == u.ID {
			continue
		}
		ipmChildren++
		owner, e := h.store.GetUserByID(ctx, ownerID)
		if e != nil {
			return "", e
		}
		fmt.Fprintf(&b, `<t:Folder><t:FolderId Id="root:%s"/><t:ParentFolderId Id="root:%s"/><t:DisplayName>%s</t:DisplayName><t:FolderClass>IPF.Note</t:FolderClass><t:TotalCount>0</t:TotalCount></t:Folder>`, xmlEscape(ownerID), xmlEscape(u.ID), xmlEscape(owner.Email))
	}
	counts, err := h.mailboxMessageCounts(ctx, mbs)
	if err != nil {
		return "", err
	}
	for _, mb := range mbs {
		parent := "root:" + u.ID
		displayName := mb.Name
		if isEWSRecoveryFolder(mb.Name) {
			parent = ewsStoreRootID(u)
		}
		if cut := strings.LastIndex(mb.Name, "/"); cut > 0 {
			for _, candidate := range mbs {
				if candidate.UserID == mb.UserID && candidate.Name == mb.Name[:cut] {
					parent = candidate.ID
					displayName = mb.Name[cut+1:]
					break
				}
			}
		}
		if parent == "root:"+u.ID {
			ipmChildren++
		}
		count := counts[mb.ID]
		children := 0
		for _, child := range mbs {
			if child.UserID == mb.UserID && strings.HasPrefix(child.Name, mb.Name+"/") && !strings.Contains(strings.TrimPrefix(child.Name, mb.Name+"/"), "/") {
				children++
			}
		}
		alias := ewsRecoveryFolderAlias(mb.Name)
		if mb.UserID == u.ID && mb.Name == "Trash" {
			alias = "deleteditems"
		}
		b.WriteString(ewsMailFolderXML(mb.ID, parent, displayName, count, children, alias, isEWSRecoveryFolder(mb.Name), mb.EWSRecoveryNS))
	}
	defaultCalendar := make(map[string]string)
	for _, cal := range cals {
		if cal.Name == "default" {
			defaultCalendar[cal.UserID] = cal.ID
		}
	}
	calendarParents := make(map[string]string, len(cals))
	calendarChildren := make(map[string]int)
	for _, cal := range cals {
		parent := "root:" + cal.UserID
		if id := defaultCalendar[cal.UserID]; id != "" && id != cal.ID {
			parent = id
		}
		calendarParents[cal.ID] = parent
		calendarChildren[parent]++
	}
	for _, cal := range cals {
		name := calendarClientName(ctx, cal)
		fmt.Fprintf(&b, `<t:CalendarFolder><t:FolderId Id="%s" ChangeKey="0"/><t:ParentFolderId Id="%s"/><t:FolderClass>IPF.Appointment</t:FolderClass><t:DisplayName>%s</t:DisplayName><t:TotalCount>0</t:TotalCount><t:ChildFolderCount>%d</t:ChildFolderCount></t:CalendarFolder>`,
			xmlEscape(cal.ID), xmlEscape(calendarParents[cal.ID]), xmlEscape(name), calendarChildren[cal.ID])
	}
	for _, ab := range abs {
		name := ab.DisplayName
		if name == "" {
			name = ab.Name
		}
		contacts, err := h.store.ListAddressObjects(ctx, ab.ID)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, `<t:ContactsFolder><t:FolderId Id="%s" ChangeKey="contact-v2"/><t:ParentFolderId Id="%s"/><t:DisplayName>%s</t:DisplayName><t:FolderClass>IPF.Contact</t:FolderClass><t:TotalCount>%d</t:TotalCount></t:ContactsFolder>`,
			xmlEscape(ab.ID), xmlEscape("root:"+u.ID), xmlEscape(name), len(contacts))
	}
	gal, err := h.galFolderXML(ctx, u)
	if err != nil {
		return "", err
	}
	b.WriteString(gal)
	for _, nf := range nfs {
		name := nf.DisplayName
		if name == "" {
			name = nf.Name
		}
		fmt.Fprintf(&b, `<t:Folder><t:FolderId Id="%s" ChangeKey="%s"/><t:ParentFolderId Id="%s"/><t:DisplayName>%s</t:DisplayName><t:FolderClass>IPF.StickyNote</t:FolderClass><t:TotalCount>0</t:TotalCount></t:Folder>`,
			xmlEscape(nf.ID), xmlEscape(nf.CTag), xmlEscape("root:"+u.ID), xmlEscape(name))
	}
	taskFolder, err := h.taskFolderXML(ctx, u, "tasks")
	if err != nil {
		return "", err
	}
	b.WriteString(taskFolder)

	if includeSystem {
		ipmChildren += calendarChildren["root:"+u.ID] + len(abs) + len(nfs) + 2 // GAL and Tasks.
		b.WriteString(ewsMailFolderXML("root:"+u.ID, ewsStoreRootID(u), "Mailbox", storage.MailboxMessageCounts{}, ipmChildren, "msgfolderroot", false, 0))
	}

	b.WriteString(`</t:Folders></m:RootFolder></m:FindFolderResponseMessage></m:ResponseMessages></m:FindFolderResponse>`)
	return b.String(), nil
}

func (h *ewsHandler) findItem(ctx context.Context, u *storage.User, body string) (string, error) {
	_ = h.store.EnsureDAVDefaults(ctx, u.ID)
	folderID, resolveErr := h.resolveEWSFolder(ctx, u, body)
	if resolveErr != nil {
		return ewsFault("ErrorFolderNotFound", "folder unavailable"), nil
	}

	setCollection := func(role string) {
		if trace := traceRequestFromContext(ctx); trace != nil {
			trace.collection = role
		}
	}
	if folderID == galFolderID(u) {
		setCollection("GAL")
		return h.findGALItems(ctx, u, body)
	}
	if name := systemFolderName(u, folderID); name == "tasks" || name == "todosearch" {
		setCollection("tasks")
		return h.findTasks(ctx, u)
	}
	if systemFolderName(u, folderID) != "" {
		return emptyEWSItems(), nil
	}
	if cal, err := h.ewsCalendar(ctx, u.ID, folderID, false); err == nil {
		setCollection("calendar")
		return h.findCalendarItems(ctx, u, cal.ID, body)
	}
	if ab, err := h.store.GetAddressBookByID(ctx, u.ID, folderID); err == nil {
		setCollection("contacts")
		return h.findContactItems(ctx, ab.ID)
	}
	if _, err := h.store.NoteFolderRightsForUser(ctx, folderID, u.ID); err == nil {
		setCollection("notes")
		return h.findNoteItems(ctx, u, folderID)
	}
	setCollection("mail")
	return h.findMailItems(ctx, u, folderID, body)
}

func (h *ewsHandler) findMailItems(ctx context.Context, u *storage.User, mailboxID string, requests ...string) (string, error) {
	if err := h.mailboxRight(ctx, u.ID, mailboxID, "r"); err != nil {
		return ewsFault("ErrorAccessDenied", "forbidden"), nil
	}
	msgs, err := h.store.ListMessages(ctx, mailboxID)
	if err != nil {
		return "", err
	}
	wantConversation := false
	findRequest := false
	var view *protocolNode
	var shape ewsMailShape
	if len(requests) > 0 {
		doc, err := parseProtocolXML([]byte(requests[0]))
		if err != nil {
			return "", err
		}
		shape = ewsMailShapeFromXML(doc.find("ItemShape"))
		wantConversation = shape.fields["item:ConversationId"] || shape.fields["message:ConversationIndex"] || shape.fields["message:ConversationTopic"] || extractTag(requests[0], "BaseShape") == "AllProperties"
		view = doc.find("IndexedPageItemView")
		find := doc.find("FindItem")
		findRequest = find != nil
		if findRequest {
			var supported bool
			msgs, supported = h.filterMailPage(ctx, msgs, doc.find("Restriction"))
			if !supported {
				return ewsOperationError("FindItem", "ErrorInvalidRestriction", "Unsupported mail restriction"), nil
			}
			if query := find.child("QueryString"); query != nil {
				terms, ok := parseEWSMailQuery(query.Text)
				if !ok {
					return ewsOperationError("FindItem", "ErrorInvalidRequest", "Unsupported mail search query"), nil
				}
				msgs, err = h.filterMailQuery(ctx, mailboxID, msgs, terms)
				if err != nil {
					return "", err
				}
			}
		}
		if sort := doc.find("SortOrder"); sort != nil && len(sort.Children) > 0 {
			fieldOrder := sort.Children[0]
			if nodeAttr(fieldOrder.child("FieldURI"), "FieldURI") == "item:DateTimeReceived" {
				descending := nodeAttr(fieldOrder, "Order") == "Descending"
				slices.SortStableFunc(msgs, func(a, b *storage.Message) int {
					if descending {
						return b.InternalDate.Compare(a.InternalDate)
					}
					return a.InternalDate.Compare(b.InternalDate)
				})
			}
		}
	}
	page, ok := parseEWSIndexedItemPage(view, len(msgs))
	if !ok {
		return ewsOperationError("FindItem", "ErrorInvalidRequest", "Invalid mail page"), nil
	}
	var mailMetadata map[string]string
	if page.start < page.end {
		mailMetadata, err = h.store.EWSMailboxMetadata(ctx, mailboxID)
		if err != nil {
			return "", err
		}
	}
	var b strings.Builder
	b.WriteString(`<m:FindItemResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types">`)
	b.WriteString(`<m:ResponseMessages><m:FindItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:RootFolder ` + page.attributes(len(msgs)) + `>`)
	b.WriteString(`<t:Items>`)
	for _, m := range msgs[page.start:page.end] {
		hdr := indexedMsgHeaders(h.ms, m)
		metadata, exists := mailMetadata[m.ID]
		if !exists {
			metadata = "{}"
		}
		conversation := ""
		if wantConversation {
			rawHeaders := readMsgHeaders(h.ms, m.FilePath)
			content := messageContent{MessageID: rawHeaders.MessageID, References: rawHeaders.References, InReplyTo: rawHeaders.InReplyTo, ThreadIndex: rawHeaders.ThreadIndex, ThreadTopic: rawHeaders.ThreadTopic, Subject: hdr.Subject, SentDate: hdr.SentDate}
			if content.MessageID == "" {
				content.MessageID = m.MessageID
			}
			conversation, err = h.ewsConversationFields(ctx, u, m, content)
			if err != nil {
				return "", err
			}
		}
		sensitivity, early, extended, flag := metadataFields(metadata, m.Flags)
		fmt.Fprintf(&b, `<t:Message><t:ItemId Id="%s" ChangeKey="%s"/>`, xmlEscape(m.ID), digest(m.ID+m.Flags+metadata))
		if findRequest {
			fmt.Fprintf(&b, `<t:ParentFolderId Id="%s"/><t:ItemClass>IPM.Note</t:ItemClass>`, xmlEscape(m.MailboxID))
			extended += shape.subjectProperties(hdr.Subject)
		}
		fmt.Fprintf(&b, `<t:Subject>%s</t:Subject>%s<t:DateTimeSent>%s</t:DateTimeSent><t:DateTimeReceived>%s</t:DateTimeReceived>%s%s%s<t:IsRead>%t</t:IsRead>%s%s</t:Message>`,
			xmlEscape(hdr.Subject), sensitivity, ewsMailSentDate(hdr.SentDate, m.InternalDate), m.InternalDate.UTC().Format("2006-01-02T15:04:05Z"), early, extended, flag, storage.HasFlag(m.Flags, `\Seen`), ewsMailThreadFields(hdr.MessageID, hdr.References, hdr.InReplyTo), conversation)
	}
	b.WriteString(`</t:Items></m:RootFolder></m:FindItemResponseMessage></m:ResponseMessages></m:FindItemResponse>`)
	return b.String(), nil
}

func (h *ewsHandler) findCalendarItems(ctx context.Context, u *storage.User, calendarID, body string) (string, error) {
	objs, err := h.store.ListCalendarObjects(ctx, calendarID)
	if err != nil {
		return "", err
	}
	doc, err := parseProtocolXML([]byte(body))
	if err != nil {
		return "", err
	}
	view := doc.find("CalendarView")
	var from, to *time.Time
	if view != nil {
		from = parseASTime(nodeAttr(view, "StartDate"))
		to = parseASTime(nodeAttr(view, "EndDate"))
		if from == nil || to == nil || !to.After(*from) || to.Sub(*from) > 366*24*time.Hour {
			return ewsOperationError("FindItem", "ErrorInvalidCalendarView", "CalendarView must span at most 366 days"), nil
		}
	}
	var b strings.Builder
	b.WriteString(`<m:FindItemResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types">`)
	b.WriteString(`<m:ResponseMessages><m:FindItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:RootFolder><t:Items>`)
	count := 0
	for _, o := range objs {
		if _, err := h.ewsCalendarObject(ctx, u.ID, o, false); err != nil {
			continue
		}
		if view != nil {
			occurrences, err := calutil.ExpandOccurrences(o.Data, *from, *to)
			if err != nil {
				return "", err
			}
			for _, instance := range occurrences {
				if len(instance.Attendees) > 0 {
					declined := false
					for _, a := range instance.Attendees {
						if strings.EqualFold(a.Email, u.Email) && a.PartStat == "DECLINED" {
							declined = true
						}
					}
					if declined {
						continue
					}
				}
				count++
				if count > 1000 {
					return ewsOperationError("FindItem", "ErrorCalendarViewRangeTooBig", "CalendarView exceeds 1000 instances"), nil
				}
				var item string
				if isRecurringCalendar(o.Data) {
					item, err = h.occurrenceXML(ctx, u, o, instance.RecurrenceID, false)
				} else {
					item, err = h.calendarItemXML(ctx, u, o, false)
				}
				if err != nil {
					return "", err
				}
				b.WriteString(item)
			}
			continue
		}
		item, err := h.calendarItemXML(ctx, u, o, false)
		if err != nil {
			return "", err
		}
		b.WriteString(item)
	}
	b.WriteString(`</t:Items></m:RootFolder></m:FindItemResponseMessage></m:ResponseMessages></m:FindItemResponse>`)
	return b.String(), nil
}

func (h *ewsHandler) findContactItems(ctx context.Context, addressBookID string) (string, error) {
	objs, err := h.store.ListAddressObjects(ctx, addressBookID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(`<m:FindItemResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types">`)
	b.WriteString(`<m:ResponseMessages><m:FindItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:RootFolder><t:Items>`)
	for _, o := range objs {
		b.WriteString(ewsContactXML(o))
	}
	b.WriteString(`</t:Items></m:RootFolder></m:FindItemResponseMessage></m:ResponseMessages></m:FindItemResponse>`)
	return b.String(), nil
}

func (h *ewsHandler) getItem(ctx context.Context, u *storage.User, body string) (string, error) {
	if out, handled, err := h.ewsOccurrence(ctx, u, body, "GetItem"); handled {
		return out, err
	}
	id := extractAttr(body, "ItemId", "Id")
	if id == "" {
		return ewsFault("ErrorInvalidId", "missing ItemId"), nil
	}
	if strings.HasPrefix(id, "ews-gal-item:") {
		return h.getGALItem(ctx, u, id)
	}
	if strings.HasPrefix(id, "task-create:") {
		var err error
		id, err = h.store.GetFlowSyncState(ctx, u.ID, "ews-tasks", strings.TrimPrefix(id, "task-create:"))
		if err != nil {
			return "", err
		}
		if id == "" {
			return ewsOperationError("GetItem", "ErrorItemNotFound", "Task unavailable"), nil
		}
	}
	if taskID(id) {
		t, err := h.getTask(ctx, u, id)
		if err != nil {
			return ewsOperationError("GetItem", "ErrorItemNotFound", "task unavailable"), nil
		}
		item, err := taskWithTodoXML(t, u.ID, body)
		return ewsNotificationSuccess("GetItem", "<m:Items>"+item+"</m:Items>"), err
	}
	// Try mail first, then calendar object / contact by scanning user collections.
	if msg, err := h.store.GetMessageByID(ctx, id); err == nil {
		return h.getMailItem(ctx, u, msg, body)
	}

	if o, err := h.store.GetCalendarObjectByID(ctx, id); err == nil {
		if _, err := h.ewsCalendarObject(ctx, u.ID, o, false); err != nil {
			return ewsFault("ErrorAccessDenied", "forbidden"), nil
		}
		item, err := h.calendarItemXML(ctx, u, o, true)
		if err != nil {
			return "", err
		}
		return ewsNotificationSuccess("GetItem", "<m:Items>"+taygaRawItem(item, body, "TaygaICalendar", o.Data)+"</m:Items>"), nil
	}
	abs, _ := h.store.ListAddressBooks(ctx, u.ID)
	for _, ab := range abs {
		objs, _ := h.store.ListAddressObjects(ctx, ab.ID)
		for _, o := range objs {
			if o.ID != id {
				continue
			}
			var b strings.Builder
			b.WriteString(`<m:GetItemResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types"><m:ResponseMessages><m:GetItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Items>`)
			b.WriteString(taygaRawItem(ewsContactXML(o), body, "TaygaVCard", o.Data))
			b.WriteString(`</m:Items></m:GetItemResponseMessage></m:ResponseMessages></m:GetItemResponse>`)
			return b.String(), nil
		}
	}
	if _, err := h.store.NoteRightsForUser(ctx, id, u.ID); err == nil {
		return h.getNoteItem(ctx, u, id)
	}
	return ewsFault("ErrorItemNotFound", "not found"), nil
}

func (h *ewsHandler) syncFolderItems(ctx context.Context, u *storage.User, body string) (string, error) {
	_ = h.store.EnsureDAVDefaults(ctx, u.ID)
	folderID, resolveErr := h.resolveEWSFolder(ctx, u, body)
	if resolveErr != nil {
		return ewsFault("ErrorFolderNotFound", "folder unavailable"), nil
	}
	syncState := storage.NewID() // UUID sync state token
	var b strings.Builder
	b.WriteString(`<m:SyncFolderItemsResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types">`)
	b.WriteString(`<m:ResponseMessages><m:SyncFolderItemsResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode>`)
	fmt.Fprintf(&b, `<m:SyncState>%s</m:SyncState><m:IncludesLastItemInRange>true</m:IncludesLastItemInRange>`, xmlEscape(syncState))
	b.WriteString(`<m:Changes>`)

	if cal, err := h.ewsCalendar(ctx, u.ID, folderID, false); err == nil {
		objs, err := h.store.ListCalendarObjects(ctx, cal.ID)
		if err != nil {
			return "", err
		}
		for _, o := range objs {
			fmt.Fprintf(&b, `<t:Create><t:CalendarItem><t:ItemId Id="%s" ChangeKey="%s"/></t:CalendarItem></t:Create>`,
				xmlEscape(o.ID), xmlEscape(o.ID))
		}
	} else if ab, err := h.store.GetAddressBookByID(ctx, u.ID, folderID); err == nil {
		objs, err := h.store.ListAddressObjects(ctx, ab.ID)
		if err != nil {
			return "", err
		}
		for _, o := range objs {
			fmt.Fprintf(&b, `<t:Create><t:Contact><t:ItemId Id="%s" ChangeKey="%s"/></t:Contact></t:Create>`,
				xmlEscape(o.ID), xmlEscape(o.ID))
		}
	} else if _, err := h.store.NoteFolderRightsForUser(ctx, folderID, u.ID); err == nil {
		items, err := h.store.ListNoteItemsInFolder(ctx, folderID, false)
		if err != nil {
			return "", err
		}
		for _, n := range items {
			fmt.Fprintf(&b, `<t:Create><t:Message><t:ItemId Id="%s" ChangeKey="%s"/></t:Message></t:Create>`,
				xmlEscape(n.ID), xmlEscape(n.ETag))
		}
	} else {
		if err := h.mailboxRight(ctx, u.ID, folderID, "r"); err != nil {
			return ewsFault("ErrorAccessDenied", "forbidden"), nil
		}
		msgs, err := h.store.ListMessages(ctx, folderID)
		if err != nil {
			return "", err
		}
		for _, m := range msgs {
			fmt.Fprintf(&b, `<t:Create><t:Message><t:ItemId Id="%s" ChangeKey="%s"/></t:Message></t:Create>`,
				xmlEscape(m.ID), xmlEscape(m.ID))
		}
	}
	b.WriteString(`</m:Changes></m:SyncFolderItemsResponseMessage></m:ResponseMessages></m:SyncFolderItemsResponse>`)
	return b.String(), nil
}

func detectEWSOp(body string) string {
	decoder := xml.NewDecoder(strings.NewReader(body))
	inBody := false
	first := true
	for {
		token, err := decoder.Token()
		if err != nil {
			return ""
		}
		switch value := token.(type) {
		case xml.StartElement:
			if first {
				first = false
				if value.Name.Local != "Envelope" {
					return value.Name.Local
				}
			}
			if inBody {
				return value.Name.Local
			}
			if value.Name.Local == "Body" {
				inBody = true
			}
		}
	}
}

func soapEnvelope(inner string) string {
	return `<?xml version="1.0" encoding="utf-8"?>` +
		`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">` +
		`<s:Header><t:ServerVersionInfo xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types" MajorVersion="15" MinorVersion="1" MajorBuildNumber="2507" MinorBuildNumber="6" Version="Exchange2016"/></s:Header><s:Body>` + inner + `</s:Body></s:Envelope>`
}

// Outlook delimits streaming responses using the Exchange SOAP envelope
// framing. Only the opening envelope carries an XML declaration.
func outlookEWSStreamEnvelope(inner string, first bool) string {
	xmlDeclaration := ""
	if first {
		xmlDeclaration = `<?xml version="1.0"?>`
	}
	const namespace = "http://schemas.xmlsoap.org/soap/envelope/"
	return xmlDeclaration + `<Envelope xmlns="` + namespace + `"><soap11:Header xmlns:soap11="` + namespace + `">` +
		`<ServerVersionInfo xmlns="` + ewsTypesNS + `" MajorVersion="15" MinorVersion="1" MajorBuildNumber="2507" MinorBuildNumber="6" Version="Exchange2016"/>` +
		`</soap11:Header><soap11:Body xmlns:soap11="` + namespace + `">` + inner + `</soap11:Body></Envelope>`
}

func ewsFault(code, msg string) string {
	return fmt.Sprintf(`<m:FaultResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages"><m:ResponseCode>%s</m:ResponseCode><m:MessageText>%s</m:MessageText></m:FaultResponse>`,
		xmlEscape(code), xmlEscape(msg))
}

func extractAttr(body, elem, attr string) string {
	decoder := xml.NewDecoder(strings.NewReader(body))
	for {
		token, err := decoder.Token()
		if err != nil {
			return ""
		}
		if start, ok := token.(xml.StartElement); ok && start.Name.Local == elem {
			for _, a := range start.Attr {
				if a.Name.Local == attr {
					return a.Value
				}
			}
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func ewsFolderReferences(body []byte) string {
	decoder := xml.NewDecoder(strings.NewReader(string(body)))
	var ids []string
	for {
		token, e := decoder.Token()
		if e != nil {
			break
		}
		if start, ok := token.(xml.StartElement); ok && (start.Name.Local == "FolderId" || start.Name.Local == "DistinguishedFolderId") {
			for _, a := range start.Attr {
				if a.Name.Local == "Id" {
					ids = append(ids, boundedLog(a.Value))
				}
			}
		}
		if len(ids) >= 32 {
			break
		}
	}
	return boundedLog(strings.Join(ids, ","))
}

// Keep base and contact properties in the EWS ContactItemType schema order.
func ewsContactXML(o *storage.AddressObject) string {
	return ewsContactWithChatXML(o, "")
}

func ewsContactWithChatXML(o *storage.AddressObject, chatURL string) string {
	c := parseVCard(o.Data)
	name := c.FN
	if name == "" {
		name = c.Email
	}
	if name == "" {
		name = c.Org
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<t:Contact><t:ItemId Id="%s" ChangeKey="%s"/><t:ParentFolderId Id="%s"/><t:ItemClass>IPM.Contact</t:ItemClass><t:Subject>%s</t:Subject>%s<t:FileAs>%s</t:FileAs><t:FileAsMapping>None</t:FileAsMapping><t:DisplayName>%s</t:DisplayName><t:GivenName>%s</t:GivenName><t:MiddleName>%s</t:MiddleName><t:CompleteName><t:FirstName>%s</t:FirstName><t:MiddleName>%s</t:MiddleName><t:LastName>%s</t:LastName><t:FullName>%s</t:FullName></t:CompleteName><t:CompanyName>%s</t:CompanyName>`, xmlEscape(o.ID), digest("contact-v2:"+o.ETag), xmlEscape(o.AddressBookID), xmlEscape(name), chatContactBodyXML(chatURL), xmlEscape(name), xmlEscape(name), xmlEscape(c.FirstName), xmlEscape(c.MiddleName), xmlEscape(c.FirstName), xmlEscape(c.MiddleName), xmlEscape(c.LastName), xmlEscape(name), xmlEscape(c.Org))
	if c.Email != "" || c.Email2 != "" {
		b.WriteString(`<t:EmailAddresses>`)
		for i, value := range []string{c.Email, c.Email2} {
			if value != "" {
				fmt.Fprintf(&b, `<t:Entry Key="EmailAddress%d">%s</t:Entry>`, i+1, xmlEscape(value))
			}
		}
		b.WriteString(`</t:EmailAddresses>`)
	}
	if c.Tel != "" || c.WorkTel != "" || c.HomeTel != "" {
		b.WriteString(`<t:PhoneNumbers>`)
		for _, p := range [][2]string{{"MobilePhone", c.Tel}, {"BusinessPhone", c.WorkTel}, {"HomePhone", c.HomeTel}} {
			if p[1] != "" {
				fmt.Fprintf(&b, `<t:Entry Key="%s">%s</t:Entry>`, p[0], xmlEscape(p[1]))
			}
		}
		b.WriteString(`</t:PhoneNumbers>`)
	}
	b.WriteString(chatHomePageXML(chatURL))
	fmt.Fprintf(&b, `<t:JobTitle>%s</t:JobTitle><t:Surname>%s</t:Surname></t:Contact>`, xmlEscape(c.Title), xmlEscape(c.LastName))
	return b.String()
}
