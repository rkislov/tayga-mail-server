// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.
package flowsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
)

// Store only the subscription's filters and the IDs and digests needed to
// resume its notification stream after a server restart.
type ewsSubscription struct {
	All     bool                             `json:"all,omitempty"`
	Folders map[string]bool                  `json:"folders,omitempty"`
	Events  map[string]bool                  `json:"events"`
	Objects map[string]ewsNotificationObject `json:"objects"`
}
type ewsNotificationObject struct {
	Parent   string `json:"p"`
	Hash     string `json:"h"`
	Key      string `json:"k,omitempty"`
	Unread   string `json:"u,omitempty"`
	Folder   bool   `json:"f,omitempty"`
	Inbox    bool   `json:"i,omitempty"`
	Calendar bool   `json:"c,omitempty"`
}

func ewsNotificationSuccess(op, content string) string {
	return fmt.Sprintf(`<m:%sResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types"><m:ResponseMessages><m:%sResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode>%s</m:%sResponseMessage></m:ResponseMessages></m:%sResponse>`, op, op, content, op, op)
}

func (h *ewsHandler) subscribeEWS(ctx context.Context, u *storage.User, body string) (string, error) {
	doc, err := parseProtocolXML([]byte(body))
	if err != nil {
		return ewsOperationError("Subscribe", "ErrorInvalidRequest", "Invalid XML"), nil
	}
	req := doc.find("StreamingSubscriptionRequest")
	if req == nil {
		return ewsOperationError("Subscribe", "ErrorInvalidRequest", "Only streaming subscriptions are supported"), nil
	}
	s := &ewsSubscription{Folders: map[string]bool{}, Events: map[string]bool{}}
	for _, a := range req.Attr {
		if a.Name.Local == "SubscribeToAllFolders" && (a.Value == "true" || a.Value == "1") {
			s.All = true
		}
	}
	if events := req.child("EventTypes"); events != nil {
		for _, e := range events.Children {
			name := strings.TrimSpace(e.Text)
			if t := traceRequestFromContext(ctx); t != nil && len(t.EWSSubscriptionEvents) < 16 {
				t.EWSSubscriptionEvents = append(t.EWSSubscriptionEvents, boundedLog(name))
			}
			switch name {
			case "CreatedEvent", "DeletedEvent", "ModifiedEvent", "MovedEvent", "CopiedEvent", "NewMailEvent", "FreeBusyChangedEvent", "StatusEvent":
				s.Events[name] = true
			default:
				return ewsOperationError("Subscribe", "ErrorInvalidEvent", "Unsupported event type"), nil
			}
		}
	}
	if len(s.Events) == 0 {
		return ewsOperationError("Subscribe", "ErrorInvalidRequest", "Event types required"), nil
	}
	if folders := req.child("FolderIds"); folders != nil {
		if len(folders.Children) > 100 {
			return ewsOperationError("Subscribe", "ErrorInvalidRequest", "Too many folders"), nil
		}
		for _, f := range folders.Children {
			id, e := h.resolveEWSFolder(ctx, u, f.render())
			if e != nil {
				return ewsOperationError("Subscribe", "ErrorFolderNotFound", "Folder unavailable"), nil
			}
			if e = h.readableEWSCollection(ctx, u, id); e != nil && systemFolderName(u, id) != "tasks" {
				return ewsOperationError("Subscribe", "ErrorAccessDenied", "Folder unavailable"), nil
			}
			s.Folders[id] = true
		}
	}
	if !s.All && len(s.Folders) == 0 {
		return ewsOperationError("Subscribe", "ErrorInvalidRequest", "Folder scope required"), nil
	}
	s.Objects, err = h.notificationSnapshot(ctx, u, s)
	if err != nil {
		return "", err
	}
	state, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	id := storage.NewID()
	if err = h.store.CreateEWSStream(ctx, u.ID, id, state); errors.Is(err, storage.ErrEWSStreamLimit) {
		return ewsOperationError("Subscribe", "ErrorExceededSubscriptionCount", "Subscription limit reached"), nil
	}
	if err != nil {
		return "", err
	}
	return ewsNotificationSuccess("Subscribe", `<m:SubscriptionId>`+xmlEscape(id)+`</m:SubscriptionId>`), nil
}

func (h *ewsHandler) unsubscribeEWS(ctx context.Context, u *storage.User, body string) (string, error) {
	id := extractTag(body, "SubscriptionId")
	err := h.store.DeleteEWSStream(ctx, u.ID, id)
	if errors.Is(err, storage.ErrNotFound) {
		return ewsOperationError("Unsubscribe", "ErrorInvalidSubscription", "Subscription unavailable"), nil
	}
	if err != nil {
		return "", err
	}
	return ewsNotificationSuccess("Unsubscribe", ""), nil
}

// Only IDs and change digests are retained. Mail bodies and attachments are never
// read to detect notifications. Folder enumeration rechecks the user's access.
func (h *ewsHandler) notificationSnapshot(ctx context.Context, u *storage.User, s *ewsSubscription) (map[string]ewsNotificationObject, error) {
	ctx = h.withGALSnapshot(ctx, u)
	out := map[string]ewsNotificationObject{}
	includeSystem := false
	if !s.All {
		for id := range s.Folders {
			if h.isOwnedEWSRecoveryFolder(ctx, u, id) {
				includeSystem = true
				break
			}
		}
	}
	listing, err := h.findFolderTree(ctx, u, includeSystem)
	if err != nil {
		return nil, err
	}
	doc, err := parseProtocolXML([]byte(listing))
	if err != nil {
		return nil, err
	}
	for _, f := range doc.find("Folders").Children {
		id := nodeAttr(f.child("FolderId"), "Id")
		if !s.All && !s.Folders[id] {
			continue
		}
		out[id] = ewsNotificationObject{
			Parent: nodeAttr(f.child("ParentFolderId"), "Id"),
			Hash:   digest(f.render()),
			Key:    nodeAttr(f.child("FolderId"), "ChangeKey"),
			Unread: f.value("UnreadCount"),
			Folder: true,
		}
		add := func(item, hash string) {
			out[item] = ewsNotificationObject{Parent: id, Hash: hash, Inbox: f.value("DisplayName") == "INBOX", Calendar: f.value("FolderClass") == "IPF.Appointment"}
		}
		switch f.value("FolderClass") {
		case "IPF.Appointment":
			items, e := h.store.ListCalendarObjects(ctx, id)
			if e != nil {
				return nil, e
			}
			batch, err := h.notificationCalendarAttachments(ctx, u.ID, items)
			if err != nil {
				return nil, err
			}
			for _, v := range items {
				if _, e := h.ewsCalendarObject(ctx, u.ID, v, false); e != nil {
					continue
				}
				files, ok := batch[v.ID]
				if !ok {
					files, err = h.store.ListCalendarEventAttachments(ctx, v.ID)
					if err != nil {
						return nil, err
					}
				}
				add(v.ID, ewsCalendarChangeKey(v, files))
			}
		case "IPF.Contact":
			if id == galFolderID(u) {
				items, e := h.galContacts(ctx, u)
				if e != nil {
					return nil, e
				}
				for _, v := range items {
					add(v.ID, v.ETag)
				}
				continue
			}
			items, e := h.store.ListAddressObjects(ctx, id)
			if e != nil {
				return nil, e
			}
			for _, v := range items {
				add(v.ID, v.ETag)
			}
		case "IPF.Task":
			if systemFolderName(u, id) == "tasks" {
				tasks, e := h.store.ListTasks(ctx, u.ID)
				if e != nil {
					return nil, e
				}
				for _, task := range tasks {
					add(task.ID, digest(taskXML(task, u.ID)))
				}
			}
		case "IPF.StickyNote":
			items, e := h.store.ListNoteItemsInFolder(ctx, id, false)
			if e != nil {
				return nil, e
			}
			for _, v := range items {
				add(v.ID, v.ETag)
			}
		default:
			items, e := h.store.ListMessages(ctx, id)
			if e != nil {
				return nil, e
			}
			if len(items) == 0 {
				continue
			}
			mailMetadata, e := h.store.EWSMailboxMetadata(ctx, id)
			if e != nil {
				return nil, e
			}
			for _, v := range items {
				metadata, exists := mailMetadata[v.ID]
				if !exists {
					metadata = "{}"
				}
				add(v.ID, digest(fmt.Sprintf("%s/%d/%s/%s", v.Flags, v.Size, v.FilePath, metadata)))
				entry := out[v.ID]
				entry.Key = digest(v.ID + v.Flags + metadata)
				out[v.ID] = entry
			}
		}
	}
	return out, nil
}

func notificationChanges(s *ewsSubscription, current map[string]ewsNotificationObject) (string, bool) {
	ids := make([]string, 0, len(current)+len(s.Objects))
	for id, v := range current {
		old, ok := s.Objects[id]
		// Adding the wire change key does not make an older checkpoint's
		// existing items look modified.
		old.Key, v.Key = "", ""
		if !ok || old != v {
			ids = append(ids, id)
		}
	}
	for id := range s.Objects {
		if _, ok := current[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	var b strings.Builder
	count := 0
	for _, id := range ids {
		old, had := s.Objects[id]
		v, exists := current[id]
		kind := "ModifiedEvent"
		if !exists {
			kind = "DeletedEvent"
			v = old
		} else if !had {
			kind = "CreatedEvent"
		} else if old.Parent != v.Parent {
			kind = "MovedEvent"
		}
		kinds := []string{kind}
		if kind == "CreatedEvent" && v.Inbox && !v.Folder {
			kinds = append(kinds, "NewMailEvent")
		}
		if v.Calendar {
			kinds = append(kinds, "FreeBusyChangedEvent")
		}
		for _, event := range kinds {
			if !s.Events[event] {
				continue
			}
			tag := "ItemId"
			if v.Folder {
				tag = "FolderId"
			}
			fmt.Fprintf(&b, `<t:%s><t:TimeStamp>%s</t:TimeStamp>`, event, time.Now().UTC().Format(time.RFC3339))
			writeEWSNotificationID(&b, tag, id, v.Key)
			writeEWSNotificationID(&b, "ParentFolderId", v.Parent, current[v.Parent].Key)
			if event == "MovedEvent" {
				writeEWSNotificationID(&b, "Old"+tag, id, old.Key)
				writeEWSNotificationID(&b, "OldParentFolderId", old.Parent, s.Objects[old.Parent].Key)
			}
			if event == "ModifiedEvent" && v.Folder && v.Unread != "" {
				fmt.Fprintf(&b, `<t:UnreadCount>%s</t:UnreadCount>`, xmlEscape(v.Unread))
			}
			fmt.Fprintf(&b, `</t:%s>`, event)
			count++
		}
		if exists {
			s.Objects[id] = v
		} else {
			delete(s.Objects, id)
		}
		if count >= 50 {
			break
		}
	}
	return b.String(), len(ids) != 0
}

func writeEWSNotificationID(out *strings.Builder, tag, id, key string) {
	fmt.Fprintf(out, `<t:%s Id="%s"`, tag, xmlEscape(id))
	if key != "" {
		fmt.Fprintf(out, ` ChangeKey="%s"`, xmlEscape(key))
	}
	out.WriteString("/>")
}

func (h *ewsHandler) streamingEventsEWS(ctx context.Context, u *storage.User, body string, recoverOutlook bool, openStream func() error) (string, error) {
	doc, err := parseProtocolXML([]byte(body))
	if err != nil {
		return "", err
	}
	ids := doc.find("SubscriptionIds")
	timeout, e := strconv.Atoi(extractTag(body, "ConnectionTimeout"))
	if ids == nil || len(ids.Children) == 0 || len(ids.Children) > 20 || e != nil || timeout < 1 || timeout > 30 {
		return ewsOperationError("GetStreamingEvents", "ErrorInvalidRequest", "Invalid subscription IDs or timeout"), nil
	}
	subscriptionIDs := make([]string, 0, len(ids.Children))
	for _, node := range ids.Children {
		id := strings.TrimSpace(node.Text)
		if id == "" || len(id) > 256 {
			return ewsOperationError("GetStreamingEvents", "ErrorInvalidRequest", "Invalid subscription ID"), nil
		}
		subscriptionIDs = append(subscriptionIDs, id)
	}
	sort.Strings(subscriptionIDs)
	// Lock database rows in a consistent order, even when clients request
	// the same subscriptions in a different order.
	subscriptionIDs = slices.Compact(subscriptionIDs)

	// Close and let the client reconnect within the HTTP server's write timeout.
	until := time.Now().Add(25 * time.Second)
	deadline := time.NewTimer(time.Until(until))
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		checkpoints := make([]storage.EWSStreamCheckpoint, len(subscriptionIDs))
		subscriptions := make([]ewsSubscription, len(subscriptionIDs))
		var unavailable []string
		for i, id := range subscriptionIDs {
			checkpoint, err := h.store.ReadEWSStream(ctx, u.ID, id)
			if errors.Is(err, storage.ErrNotFound) && recoverOutlook && len(subscriptionIDs) == 1 {
				recoverOutlook = false
				checkpoint, err = h.restoreOutlookStream(ctx, u, id)
			}
			if errors.Is(err, storage.ErrNotFound) {
				unavailable = append(unavailable, id)
				continue
			}
			if err != nil {
				return "", err
			}
			if err := json.Unmarshal(checkpoint.State, &subscriptions[i]); err != nil {
				return "", err
			}
			checkpoint.State = nil
			checkpoints[i] = checkpoint
		}
		if len(unavailable) > 0 {
			return ewsStreamsNotFound(unavailable), nil
		}
		if openStream != nil {
			if err := openStream(); err != nil {
				return "", err
			}
			openStream = nil
		}

		response, err := h.waitEWSStream(ctx, u, checkpoints, subscriptions, ticker.C, deadline.C)
		if err != nil {
			return "", err
		}
		// No notification is sent unless every subscription is still owned by
		// this user and the batch advances from the versions we read. A concurrent
		// request or unsubscribe wins the race; reload rather than overwrite it.
		applied, err := h.store.AdvanceEWSStreams(ctx, u.ID, checkpoints)
		if err != nil {
			return "", err
		}
		if applied {
			return response, nil
		}
		// The timer may have fired before the competing update. Return a clean
		// closure once the budget is spent, instead of waiting on a drained timer.
		if !time.Now().Before(until) {
			return ewsNotificationSuccess("GetStreamingEvents", `<m:ConnectionStatus>Closed</m:ConnectionStatus>`), nil
		}
	}
}

func (h *ewsHandler) restoreOutlookStream(ctx context.Context, u *storage.User, id string) (storage.EWSStreamCheckpoint, error) {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id || parsed.Variant() != uuid.RFC4122 || parsed.Version() != 4 {
		return storage.EWSStreamCheckpoint{}, storage.ErrNotFound
	}
	inbox, err := h.store.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if err != nil {
		return storage.EWSStreamCheckpoint{}, err
	}
	// With no stored checkpoint there is no trustworthy folder filter to
	// replay. A legacy ID can start a fresh stream for the owner's Inbox.
	subscription := ewsSubscription{
		Folders: map[string]bool{inbox.ID: true},
		Events:  map[string]bool{"CreatedEvent": true, "DeletedEvent": true, "ModifiedEvent": true, "MovedEvent": true, "NewMailEvent": true},
	}
	state, err := json.Marshal(subscription)
	if err != nil {
		return storage.EWSStreamCheckpoint{}, err
	}
	if err = h.store.RestoreEWSStream(ctx, u.ID, id, state); err != nil && !errors.Is(err, storage.ErrEWSStreamLimit) {
		return storage.EWSStreamCheckpoint{}, err
	}
	if err == nil {
		if t := traceRequestFromContext(ctx); t != nil {
			t.EWSStreamRecovered = true
		}
	}
	// Another request may have recovered the stream first. Re-read the
	// winning checkpoint and never emit events from an uncommitted snapshot.
	return h.store.ReadEWSStream(ctx, u.ID, id)
}

func ewsStreamsNotFound(ids []string) string {
	var invalid strings.Builder
	for _, id := range ids {
		// Exchange sends failed IDs in the messages namespace. The EWS
		// Managed API reads this namespace when assigning errors to streams.
		fmt.Fprintf(&invalid, `<m:SubscriptionId>%s</m:SubscriptionId>`, xmlEscape(id))
	}
	return `<m:GetStreamingEventsResponse` + ewsNamespaces + `><m:ResponseMessages><m:GetStreamingEventsResponseMessage ResponseClass="Error">` +
		`<m:MessageText>Subscription unavailable</m:MessageText><m:ResponseCode>ErrorSubscriptionNotFound</m:ResponseCode><m:DescriptiveLinkKey>0</m:DescriptiveLinkKey>` +
		`<m:ErrorSubscriptionIds>` + invalid.String() + `</m:ErrorSubscriptionIds>` +
		`</m:GetStreamingEventsResponseMessage></m:ResponseMessages></m:GetStreamingEventsResponse>`
}

func (h *ewsHandler) waitEWSStream(ctx context.Context, u *storage.User, checkpoints []storage.EWSStreamCheckpoint, subscriptions []ewsSubscription, tick, deadline <-chan time.Time) (string, error) {
	for {
		var notifications strings.Builder
		for i := range subscriptions {
			subscription := &subscriptions[i]
			current, err := h.notificationSnapshot(ctx, u, subscription)
			if err != nil {
				return "", err
			}
			var changes string
			advanced := true
			if subscription.Objects == nil {
				// A recovered Inbox stream starts at the current snapshot.
				// Existing messages do not become new-mail notifications.
				subscription.Objects = current
			} else {
				changes, advanced = notificationChanges(subscription, current)
			}
			if advanced {
				checkpoints[i].State, err = json.Marshal(subscription)
				if err != nil {
					return "", err
				}
			}
			if changes != "" {
				fmt.Fprintf(&notifications, `<m:Notification><t:SubscriptionId>%s</t:SubscriptionId>%s</m:Notification>`, xmlEscape(checkpoints[i].ID), changes)
			}
		}
		if notifications.Len() > 0 {
			return ewsNotificationSuccess("GetStreamingEvents", `<m:Notifications>`+notifications.String()+`</m:Notifications>`), nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline:
			for _, checkpoint := range checkpoints {
				fmt.Fprintf(&notifications, `<m:Notification><t:SubscriptionId>%s</t:SubscriptionId><t:StatusEvent/></m:Notification>`, xmlEscape(checkpoint.ID))
			}
			return ewsNotificationSuccess("GetStreamingEvents", `<m:Notifications>`+notifications.String()+`</m:Notifications>`), nil
		case <-tick:
		}
	}
}

// Batch only owned events with no active invitation. Shared calendars and
// invitation copies retain their source validation and individual file lookup.
// This metadata never authorizes access; ewsCalendarObject still checks each item.
func (h *ewsHandler) notificationCalendarAttachments(ctx context.Context, user string, objects []*storage.CalendarObject) (map[string][]*storage.CalendarAttachment, error) {
	reader, ok := h.store.(storage.CalendarAttachmentBatchReader)
	if !ok || len(objects) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(objects))
	for _, o := range objects {
		ids = append(ids, o.ID)
	}
	batch, err := reader.ReadCalendarAttachmentBatch(ctx, user, ids, true)
	if err != nil {
		return nil, err
	}
	result := make(map[string][]*storage.CalendarAttachment, len(batch))
	for id, item := range batch {
		if item.Individual {
			continue
		}
		files := make([]*storage.CalendarAttachment, 0, len(item.Files))
		for _, f := range item.Files {
			files = append(files, &storage.CalendarAttachment{ID: f.ID, Filename: f.Filename, ContentType: f.ContentType, Size: f.Size})
		}
		result[id] = files
	}
	return result, nil
}
