package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tayga/tms/internal/mailcompose"
	"github.com/tayga/tms/internal/mailsearch"
	"github.com/tayga/tms/internal/smime"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) handleMail(w http.ResponseWriter, r *http.Request) {
	au, err := s.userFromBearer(r)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/mail")
	path = strings.Trim(path, "/")
	parts := splitPath(path)

	switch {
	case r.Method == http.MethodGet && path == "senders":
		addresses, err := s.store.SenderAddresses(r.Context(), au.ID)
		if err != nil {
			writeJSON(w, 503, map[string]string{"error": "sender lookup unavailable"})
			return
		}
		identities := make([]map[string]string, 0, len(addresses))
		for _, address := range addresses {
			identities = append(identities, map[string]string{"email": address, "mode": "send_as"})
		}
		actor, err := s.store.GetUserByID(r.Context(), au.ID)
		if err != nil {
			writeJSON(w, 503, map[string]string{"error": "sender lookup unavailable"})
			return
		}
		grants, err := s.store.ListDelegationsFor(r.Context(), au.ID)
		if err != nil {
			writeJSON(w, 503, map[string]string{"error": "sender lookup unavailable"})
			return
		}
		for _, grant := range grants {
			if !grant.CanSendOnBehalf {
				continue
			}
			owner, err := s.store.GetUserByID(r.Context(), grant.OwnerID)
			if err != nil {
				if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrUnauthorized) {
					continue
				}
				writeJSON(w, 503, map[string]string{"error": "sender lookup unavailable"})
				return
			}
			if owner.Enabled && owner.TenantID == actor.TenantID && owner.AuthSource != "resource" {
				identities = append(identities, map[string]string{"email": owner.Email, "mode": "on_behalf"})
			}
		}
		writeJSON(w, 200, map[string]any{"addresses": addresses, "identities": identities, "default": au.Email})
	case r.Method == http.MethodGet && path == "limits":
		s.mailAttachmentLimits(w, r, au)
	case r.Method == http.MethodPost && path == "attachments":
		s.mailAttachmentInfo(w, r, au)
	case len(parts) == 1 && parts[0] == "mailboxes" && r.Method == http.MethodPost:
		s.mailCreateFolder(w, r, au)
	case len(parts) == 2 && parts[0] == "mailboxes" && parts[1] == "order" && r.Method == http.MethodPut:
		s.mailFolderOrder(w, r, au)
	case len(parts) == 2 && parts[0] == "mailboxes" && (r.Method == http.MethodPatch || r.Method == http.MethodDelete):
		s.mailChangeFolder(w, r, au, parts[1])
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "mailboxes":
		s.mailListMailboxes(w, r, au)
	case len(parts) >= 3 && parts[0] == "mailboxes" && parts[2] == "acl":
		s.handleMailboxACL(w, r, au, parts[1])
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "mailboxes" && parts[2] == "messages":
		s.mailListMessages(w, r, au, parts[1])
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "search":
		s.mailSearch(w, r, au)
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "messages" && parts[2] == "attachments":
		s.mailDownloadAttachment(w, r, au, parts[1], parts[3])
	case r.Method == http.MethodPost && len(parts) == 5 && parts[0] == "messages" && parts[2] == "attachments" && parts[4] == "prepare":
		s.mailPrepareForwardAttachment(w, r, au, parts[1], parts[3])
	case (r.Method == http.MethodGet || r.Method == http.MethodPost) && len(parts) == 3 && parts[0] == "messages" && parts[2] == "travel":
		s.mailTravelDrafts(w, r, au, parts[1])
	case r.Method == http.MethodPost && path == "messages/batch":
		s.mailBatch(w, r, au)
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "messages" && parts[2] == "smime":
		s.mailDecryptSMIME(w, r, au, parts[1])
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "messages":
		s.mailGetMessage(w, r, au, parts[1])
	case r.Method == http.MethodPatch && len(parts) == 2 && parts[0] == "messages":
		s.mailPatchMessage(w, r, au, parts[1])
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "messages" && parts[2] == "move":
		s.mailMoveMessage(w, r, au, parts[1])
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "messages" && parts[2] == "archive":
		s.mailArchiveMessage(w, r, au, parts[1])
	case r.Method == http.MethodDelete && len(parts) == 2 && parts[0] == "messages":
		s.mailDeleteMessage(w, r, au, parts[1])
	case len(parts) == 3 && parts[0] == "messages" && parts[2] == "snooze" && (r.Method == http.MethodPost || r.Method == http.MethodDelete):
		s.mailSnooze(w, r, au, parts[1])
	case path == "scheduled" && r.Method == http.MethodGet:
		s.mailScheduledList(w, r, au)
	case len(parts) == 2 && parts[0] == "scheduled" && r.Method == http.MethodDelete:
		s.mailScheduledCancel(w, r, au, parts[1])
	case r.Method == http.MethodPost && len(parts) == 1 && parts[0] == "send":
		s.mailSend(w, r, au)
	case len(parts) > 0 && parts[0] == "vacation":
		s.handleVacation(w, r)
	case len(parts) > 0 && parts[0] == "delegates":
		s.handleDelegates(w, r)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func splitPath(path string) []string {
	if path == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(path, "/") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (s *Server) mailListMailboxes(w http.ResponseWriter, r *http.Request, au *authUser) {
	ctx := r.Context()
	root := s.ms.UserRoot(au.Email)
	if _, err := s.store.EnsureMailbox(ctx, au.ID, "INBOX", root); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	for _, name := range []string{"Sent", "Drafts", "Trash", "Junk", "Archive"} {
		p, err := s.ms.EnsureFolder(au.Email, name)
		if err != nil {
			continue
		}
		_, _ = s.store.EnsureMailbox(ctx, au.ID, name, p)
	}
	mbs, err := s.store.ListMailboxes(ctx, au.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(mbs))
	seen := map[string]struct{}{}
	var countErr error
	appendMB := func(mb *storage.Mailbox, shared bool) {
		if _, ok := seen[mb.ID]; ok {
			return
		}
		seen[mb.ID] = struct{}{}
		msgs, err := s.store.ListMessages(ctx, mb.ID)
		if err != nil {
			countErr = err
			return
		}
		unread := 0
		for _, m := range msgs {
			if !strings.Contains(strings.ToUpper(m.Flags), `\SEEN`) {
				unread++
			}
		}
		name := mb.Name
		if shared {
			name = mb.Name + " (shared)"
		}
		out = append(out, map[string]any{
			"id": mb.ID, "name": name, "messages": len(msgs), "unread": unread, "shared": shared, "can_manage": s.mailboxAllows(r, au, mb, "t"), "owner_id": mb.UserID, "owner_email": calendarOwnerLabel(s, r, mb.UserID), "role": storage.SystemMailboxRole(mb.Name), "system": storage.SystemMailboxRole(mb.Name) != "",
		})
	}
	for _, mb := range mbs {
		appendMB(mb, false)
	}
	if shared, err := s.store.ListSharedMailboxes(ctx, au.ID); err == nil {
		for _, mb := range shared {
			appendMB(mb, true)
		}
	}
	if countErr != nil {
		writeJSON(w, 500, map[string]string{"error": countErr.Error()})
		return
	}
	var order []string
	if raw, ok, err := s.store.GetSetting(ctx, "ui.mailfolders."+au.ID); err == nil && ok {
		_ = json.Unmarshal([]byte(raw), &order)
	}
	writeJSON(w, http.StatusOK, map[string]any{"mailboxes": out, "order": order})
}

func (s *Server) mailboxOwned(r *http.Request, au *authUser, mailboxID string) (*storage.Mailbox, int) {
	mb, err := s.store.GetMailboxByID(r.Context(), mailboxID)
	if err != nil {
		if err == storage.ErrNotFound {
			return nil, http.StatusNotFound
		}
		return nil, http.StatusInternalServerError
	}
	if mb.UserID == au.ID {
		return mb, 0
	}
	rights, err := s.store.MailboxRightsForUser(r.Context(), mailboxID, au.ID)
	if err != nil || rights == "" || !strings.Contains(rights, "r") {
		return nil, http.StatusForbidden
	}
	return mb, 0
}

func (s *Server) messageOwned(r *http.Request, au *authUser, messageID string) (*storage.Message, *storage.Mailbox, int) {
	msg, err := s.store.GetMessageByID(r.Context(), messageID)
	if err != nil {
		if err == storage.ErrNotFound {
			return nil, nil, http.StatusNotFound
		}
		return nil, nil, http.StatusInternalServerError
	}
	mb, code := s.mailboxOwned(r, au, msg.MailboxID)
	if code != 0 {
		return nil, nil, code
	}
	return msg, mb, 0
}

func (s *Server) mailListMessages(w http.ResponseWriter, r *http.Request, au *authUser, mailboxID string) {
	mb, code := s.mailboxOwned(r, au, mailboxID)
	if code != 0 {
		writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
		return
	}
	limit, offset := 100, 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}
	filter := r.URL.Query().Get("filter")
	var msgs []*storage.Message
	total := 0
	pager, paged := s.store.(storage.MessagePageReader)
	sortBy := r.URL.Query().Get("sort")
	if paged && sortBy != "from" && sortBy != "subject" && filter != "attachments" && filter != "unread" && filter != "flagged" {
		page, err := pager.ListMessagePage(r.Context(), mb.ID, limit, offset, r.URL.Query().Get("order") == "asc")
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		msgs, total, offset = page.Messages, page.Total, page.Offset
	} else {
		var err error
		msgs, err = s.store.ListMessages(r.Context(), mb.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		filtered := msgs[:0]
		for _, msg := range msgs {
			flags := strings.ToUpper(msg.Flags)
			if filter == "attachments" && !s.hasMailAttachments(msg.FilePath) {
				continue
			}
			if filter == "unread" && strings.Contains(flags, `\SEEN`) {
				continue
			}
			if filter == "flagged" && !strings.Contains(flags, `\FLAGGED`) {
				continue
			}
			filtered = append(filtered, msg)
		}
		msgs = filtered
		sortField := r.URL.Query().Get("sort")
		ascending := r.URL.Query().Get("order") == "asc"
		sort.SliceStable(msgs, func(i, j int) bool {
			x, y := msgs[i], msgs[j]
			comparison := 0
			switch sortField {
			case "from":
				comparison = strings.Compare(strings.ToLower(mailsearch.DecodeHeader(x.FromAddr)), strings.ToLower(mailsearch.DecodeHeader(y.FromAddr)))
			case "subject":
				comparison = strings.Compare(strings.ToLower(mailsearch.DecodeHeader(x.Subject)), strings.ToLower(mailsearch.DecodeHeader(y.Subject)))
			default:
				if x.InternalDate.Before(y.InternalDate) {
					comparison = -1
				} else if x.InternalDate.After(y.InternalDate) {
					comparison = 1
				}
			}
			if comparison == 0 {
				comparison = strings.Compare(x.ID, y.ID)
			}
			if ascending {
				return comparison < 0
			}
			return comparison > 0
		})
		if offset > len(msgs) {
			offset = len(msgs)
		}
		end := offset + limit
		if end > len(msgs) {
			end = len(msgs)
		}
		msgs = msgs[offset:end]
		total = len(filtered)
	}
	canManage := s.mailboxAllows(r, au, mb, "t")
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		subject, from, to, date := mailsearch.DecodeHeader(m.Subject), mailsearch.DecodeHeader(m.FromAddr), mailsearch.DecodeHeader(m.ToAddr), m.DateHdr
		if subject == "" && from == "" {
			hdr := s.parseMsgHeaders(m.FilePath)
			subject, from, to, date = hdr.Subject, hdr.From, hdr.To, hdr.Date
			if subject != "" || from != "" {
				_ = s.store.UpdateMessageHeaders(r.Context(), m.ID, subject, from, to, date)
				raw, _ := s.ms.Read(m.FilePath)
				if len(raw) > 0 {
					_ = mailsearch.Index(r.Context(), s.store, m.ID, raw)
				}
			}
		}
		if subject == "" {
			subject = "(no subject)"
		}
		out = append(out, map[string]any{
			"id": m.ID, "uid": m.UID, "mailbox_id": m.MailboxID, "owner_id": mb.UserID, "can_manage": canManage,
			"size": m.Size, "flags": m.Flags, "color": messageColor(m.Flags),
			"internal_date":   m.InternalDate.UTC().Format(time.RFC3339),
			"message_id":      m.MessageID,
			"subject":         subject,
			"has_attachments": s.mailListMetadata(m.FilePath).HasAttachments,
			"snippet":         s.mailListMetadata(m.FilePath).Snippet,
			"from":            from,
			"to":              to,
			"date":            date,
			"archived":        m.Archived,
			"seen":            strings.Contains(strings.ToUpper(m.Flags), `\SEEN`),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"messages": out, "total": total, "offset": offset, "limit": limit,
	})
}

func (s *Server) mailGetMessage(w http.ResponseWriter, r *http.Request, au *authUser, messageID string) {
	msg, mb, code := s.messageOwned(r, au, messageID)
	if code != 0 {
		writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
		return
	}
	raw, err := s.ms.Read(msg.FilePath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "read failed"})
		return
	}
	parsed := parseMailForViewer(raw)
	senderEmail := ""
	if address, e := mail.ParseAddress(parsed.From); e == nil {
		senderEmail = strings.ToLower(address.Address)
	}
	senderAddresses, err := s.store.SenderAddresses(r.Context(), au.ID)
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "sender lookup unavailable"})
		return
	}
	replyTo, replyCC := replyRecipients(parsed, au.Email, senderAddresses...)
	replyFrom := au.Email
	own := map[string]bool{}
	for _, address := range senderAddresses {
		own[address] = true
	}
	for _, header := range []string{parsed.To, parsed.Cc} {
		addresses, _ := mail.ParseAddressList(header)
		for _, address := range addresses {
			if own[strings.ToLower(address.Address)] {
				replyFrom = strings.ToLower(address.Address)
				break
			}
		}
		if replyFrom != au.Email {
			break
		}
	}
	// Replies opened in a delegated mailbox retain that mailbox's identity,
	// including grants that allow only Send on behalf.
	if mb.UserID != au.ID {
		if grant, err := s.store.GetMailboxDelegate(r.Context(), mb.UserID, au.ID); err == nil && (grant.CanSendAs || grant.CanSendOnBehalf) {
			if owner, err := s.store.GetUserByID(r.Context(), mb.UserID); err == nil {
				replyFrom = owner.Email
			}
		}
	}
	// Background mobile downloads use peek to keep unread messages unread.
	if r.URL.Query().Get("peek") != "1" && !strings.Contains(strings.ToUpper(msg.Flags), `\SEEN`) {
		flags := storage.NormalizeFlags(append(storage.ParseFlags(msg.Flags), `\Seen`))
		_ = s.store.UpdateMessageFlags(r.Context(), msg.ID, flags)
		msg.Flags = flags
	}
	var snoozedUntil *time.Time
	if mb.UserID == au.ID && mb.Name == storage.SnoozedMailbox {
		if when, err := s.store.SnoozedUntil(r.Context(), au.ID, msg.ID, mb.ID); err == nil {
			snoozedUntil = &when
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": msg.ID, "mailbox_id": msg.MailboxID, "uid": msg.UID, "owner_id": mb.UserID, "can_manage": s.mailboxAllows(r, au, mb, "t"),
		"snoozed_until": snoozedUntil,
		"size":          msg.Size, "flags": msg.Flags, "color": messageColor(msg.Flags),
		"internal_date": msg.InternalDate.UTC().Format(time.RFC3339),
		"message_id":    msg.MessageID,
		"subject":       parsed.Subject,
		"from":          parsed.From,
		"sender":        parsed.Sender,
		"sender_email":  senderEmail,
		"reply_to":      parsed.ReplyTo,
		"reply_from":    replyFrom,
		"reply_all_to":  replyTo,
		"reply_all_cc":  replyCC,
		"to":            parsed.To,
		"cc":            parsed.Cc,
		"date":          parsed.Date,
		"text":          parsed.Text,
		"html":          parsed.HTML,
		"attachments":   parsed.Attachments,
		"smime":         parsed.SMIME,
	})
}

func (s *Server) mailPatchMessage(w http.ResponseWriter, r *http.Request, au *authUser, messageID string) {
	unlock := s.lockMailMessage(messageID)
	defer unlock()
	msg, mb, code := s.messageOwned(r, au, messageID)
	if code != 0 {
		writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
		return
	}
	var req struct {
		Flags   *[]string `json:"flags"`
		Add     []string  `json:"add_flags"`
		Remove  []string  `json:"remove_flags"`
		Seen    *bool     `json:"seen"`
		Flagged *bool     `json:"flagged"`
		Color   *string   `json:"color"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if !s.mailboxAllows(r, au, mb, "w") && (req.Flags != nil || len(req.Add) > 0 || len(req.Remove) > 0 || req.Flagged != nil || req.Color != nil) {
		writeJSON(w, 403, map[string]string{"error": "message management permission required"})
		return
	}
	flags := storage.ParseFlags(msg.Flags)
	if req.Flags != nil {
		flags = *req.Flags
	}
	for _, f := range req.Add {
		flags = append(flags, f)
	}
	for _, rem := range req.Remove {
		flags = removeFlag(flags, rem)
	}
	if req.Seen != nil {
		flags = removeFlag(flags, `\Seen`)
		if *req.Seen {
			flags = append(flags, `\Seen`)
		}
	}
	if req.Flagged != nil {
		flags = removeFlag(flags, `\Flagged`)
		if *req.Flagged {
			flags = append(flags, `\Flagged`)
		}
	}
	if req.Color != nil {
		if *req.Color != "" && !mailColors[*req.Color] {
			writeJSON(w, 400, map[string]string{"error": "invalid color"})
			return
		}
		flags = withMailColor(flags, *req.Color)
	}
	flagStr := storage.NormalizeFlags(flags)
	if err := s.store.UpdateMessageFlags(r.Context(), msg.ID, flagStr); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": msg.ID, "flags": flagStr})
}

func removeFlag(flags []string, want string) []string {
	want = strings.ToUpper(want)
	var out []string
	for _, f := range flags {
		if strings.ToUpper(f) != want {
			out = append(out, f)
		}
	}
	return out
}

func (s *Server) mailMoveMessage(w http.ResponseWriter, r *http.Request, au *authUser, messageID string) {
	unlock := s.lockMailMessage(messageID)
	defer unlock()
	msg, mb, code := s.messageOwned(r, au, messageID)
	if code != 0 {
		writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
		return
	}
	if !s.mailboxAllows(r, au, mb, "t") {
		writeJSON(w, 403, map[string]string{"error": "message management permission required"})
		return
	}
	var req struct {
		MailboxID string `json:"mailbox_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.MailboxID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mailbox_id required"})
		return
	}
	dst, code := s.mailboxOwned(r, au, req.MailboxID)
	if code != 0 {
		writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
		return
	}
	moved, err := s.moveWebMessage(r.Context(), au, msg, dst)
	if err != nil {
		s.mailMutationError(w, msg.ID, err)
		return
	}
	writeJSON(w, 200, map[string]any{"id": moved.ID, "mailbox_id": moved.MailboxID, "uid": moved.UID, "archived": moved.Archived, "size": moved.Size})
}

func (s *Server) mailArchiveMessage(w http.ResponseWriter, r *http.Request, au *authUser, messageID string) {
	unlock := s.lockMailMessage(messageID)
	defer unlock()
	msg, mb, code := s.messageOwned(r, au, messageID)
	if code != 0 {
		writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
		return
	}
	if !s.mailboxAllows(r, au, mb, "t") {
		writeJSON(w, 403, map[string]string{"error": "message management permission required"})
		return
	}
	owner, err := s.store.GetUserByID(r.Context(), mb.UserID)
	if err != nil {
		s.mailMutationError(w, msg.ID, err)
		return
	}
	path, err := s.ms.EnsureFolder(owner.Email, "Archive")
	if err != nil {
		s.mailMutationError(w, msg.ID, err)
		return
	}
	archive, err := s.store.EnsureMailbox(r.Context(), owner.ID, "Archive", path)
	if err != nil {
		s.mailMutationError(w, msg.ID, err)
		return
	}
	moved, err := s.moveWebMessage(r.Context(), au, msg, archive)
	if err != nil {
		s.mailMutationError(w, msg.ID, err)
		return
	}
	writeJSON(w, 200, map[string]any{"id": moved.ID, "mailbox_id": moved.MailboxID, "uid": moved.UID, "archived": moved.Archived, "size": moved.Size})
}

func (s *Server) mailSearch(w http.ResponseWriter, r *http.Request, au *authUser) {
	q := r.URL.Query().Get("q")
	mailboxID := r.URL.Query().Get("mailbox_id")
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	if mailboxID != "" {
		if _, code := s.mailboxOwned(r, au, mailboxID); code != 0 {
			writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
			return
		}
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	pq := mailsearch.ParseQuery(q)
	hits, err := s.store.SearchMessages(r.Context(), au.ID, mailboxID, pq.From, pq.To, pq.Subject, pq.FTSQuery(), limit+1, storage.MessageSearchOptions{Offset: offset, Sort: r.URL.Query().Get("sort"), Ascending: r.URL.Query().Get("order") == "asc", Filter: r.URL.Query().Get("filter")})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	hasMore := len(hits) > limit
	if hasMore {
		hits = hits[:limit]
	}
	mailboxes := map[string]*storage.Mailbox{}
	management := map[string]bool{}
	out := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		m := h.Message
		mb := mailboxes[m.MailboxID]
		if mb == nil {
			var code int
			mb, code = s.mailboxOwned(r, au, m.MailboxID)
			if code != 0 {
				continue
			}
			mailboxes[m.MailboxID] = mb
			management[m.MailboxID] = s.mailboxAllows(r, au, mb, "t")
		}
		subj := mailsearch.DecodeHeader(m.Subject)
		if subj == "" {
			subj = "(no subject)"
		}
		out = append(out, map[string]any{
			"id": m.ID, "uid": m.UID, "mailbox_id": m.MailboxID, "owner_id": mb.UserID, "can_manage": management[m.MailboxID],
			"mailbox_name": h.MailboxName,
			"size":         m.Size, "flags": m.Flags,
			"internal_date":   m.InternalDate.UTC().Format(time.RFC3339),
			"message_id":      m.MessageID,
			"subject":         subj,
			"has_attachments": s.hasMailAttachments(m.FilePath),
			"from":            mailsearch.DecodeHeader(m.FromAddr),
			"to":              mailsearch.DecodeHeader(m.ToAddr),
			"date":            m.DateHdr,
			"archived":        m.Archived,
			"snippet":         h.Snippet,
			"rank":            h.Rank,
			"seen":            strings.Contains(strings.ToUpper(m.Flags), `\SEEN`),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out, "q": q, "offset": offset, "limit": limit, "has_more": hasMore})
}

func (s *Server) mailDeleteMessage(w http.ResponseWriter, r *http.Request, au *authUser, messageID string) {
	unlock := s.lockMailMessage(messageID)
	defer unlock()
	msg, mb, code := s.messageOwned(r, au, messageID)
	if code != 0 {
		writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
		return
	}
	status, err := s.deleteWebMessage(r.Context(), au, msg, mb)
	if err != nil {
		s.mailMutationError(w, msg.ID, err)
		return
	}
	writeJSON(w, 200, map[string]string{"status": status})
}

func (s *Server) mailSend(w http.ResponseWriter, r *http.Request, au *authUser) {
	var req struct {
		From        string               `json:"from"`
		SenderMode  string               `json:"sender_mode"`
		To          []string             `json:"to"`
		Cc          []string             `json:"cc"`
		Bcc         []string             `json:"bcc"`
		Subject     string               `json:"subject"`
		Text        string               `json:"text"`
		HTML        string               `json:"html"`
		Attachments []outgoingAttachment `json:"attachments"`
		SendAt      *time.Time           `json:"send_at,omitempty"`
		SMIME       *smime.SendOptions   `json:"smime,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.SendAt != nil && !req.SendAt.After(time.Now()) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "scheduled time must be in the future"})
		return
	}
	to := normalizeAddrs(req.To)
	cc := normalizeAddrs(req.Cc)
	bcc := normalizeAddrs(req.Bcc)
	if len(to) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "to required"})
		return
	}
	if req.SMIME != nil {
		w.Header().Set("Cache-Control", "private, no-store")
		if !smimeSecureTransport(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "S/MIME requires HTTPS"})
			return
		}
		if req.SMIME.Encrypting() && len(bcc) != 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "S/MIME encryption requires messages with Bcc to be sent separately"})
			return
		}
		for _, address := range append(append(append([]string{}, to...), cc...), bcc...) {
			parsed, err := mail.ParseAddress(address)
			if err != nil || parsed.Address != address {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid S/MIME recipient address"})
				return
			}
		}
	}
	user, err := s.store.GetUserByID(r.Context(), au.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "user lookup failed"})
		return
	}
	from := strings.ToLower(strings.TrimSpace(req.From))
	if from == "" {
		from = user.Email
	}
	parsedFrom, parseErr := mail.ParseAddress(from)
	if parseErr != nil || parsedFrom.Address != from {
		writeJSON(w, 400, map[string]string{"error": "invalid sender address"})
		return
	}
	owner, err := storage.AuthorizeMailSender(r.Context(), s.store, user.ID, from, req.SenderMode)
	if err != nil && !errors.Is(err, storage.ErrUnauthorized) && !errors.Is(err, storage.ErrNotFound) {
		writeJSON(w, 503, map[string]string{"error": "sender lookup unavailable"})
		return
	}
	if err != nil {
		writeJSON(w, 403, map[string]string{"error": "sender address is not authorized"})
		return
	}
	msgid := fmt.Sprintf("<%d.%s@tayga>", time.Now().UnixNano(), strings.ReplaceAll(au.ID, "-", "")[:8])
	inlineHTML, inlineImages, err := prepareInlineMailImages(req.HTML)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	raw := buildOutgoingMIME(from, owner.DisplayName, to, cc, bcc, req.Subject, req.Text, inlineHTML, msgid)
	if req.SenderMode == "on_behalf" {
		raw = append([]byte("Sender: "+(&mail.Address{Name: user.DisplayName, Address: user.Email}).String()+"\r\n"), raw...)
	}
	raw, err = attachInlineMailImages(raw, inlineImages)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}

	files, err := s.resolveOutgoingFiles(au.ID, req.Attachments)
	if err == nil {
		raw, err = attachOutgoingFiles(raw, files)
	}
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if int64(len(raw)) > s.mailLimits(r, user)["message_bytes"] {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Письмо превышает лимит сервера. Отправьте вложения ссылками или уменьшите текст письма."})
		return
	}

	// Resolve the complete envelope before saving or delivering anything.
	all := append(append(append([]string{}, to...), cc...), bcc...)
	var local, remote []string
	var scheduledTargets []storage.ScheduledMailTarget
	seen := map[string]bool{}
	for _, addr := range all {
		users, err := s.store.ResolveRecipients(r.Context(), addr)
		if err == nil {
			direct := false
			if len(users) == 1 {
				_, e := s.store.ResolveRecipient(r.Context(), addr)
				direct = e == nil
			}
			if req.SMIME != nil && req.SMIME.Encrypting() && !direct {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "S/MIME encryption requires individual recipients instead of distribution groups"})
				return
			}
			for _, recipient := range users {
				key := "local:" + recipient.ID
				if !seen[key] {
					address := recipient.Email
					if direct {
						address = addr
					}
					local = append(local, address)
					if req.SendAt != nil {
						scheduledTargets = append(scheduledTargets, storage.ScheduledMailTarget{Address: address, UserID: recipient.ID, Mailbox: "INBOX"})
					}
					seen[key] = true
				}
			}
		} else if errors.Is(err, storage.ErrNotFound) {
			if _, lookupErr := s.store.ResolveMailDomain(r.Context(), storage.DomainOfEmail(addr)); lookupErr == nil {
				writeJSON(w, 400, map[string]string{"error": "local recipient not found"})
				return
			} else if !errors.Is(lookupErr, storage.ErrNotFound) {
				writeJSON(w, 503, map[string]string{"error": "recipient lookup unavailable"})
				return
			}

			if !seen["remote:"+addr] {
				remote = append(remote, addr)
				if req.SendAt != nil {
					scheduledTargets = append(scheduledTargets, storage.ScheduledMailTarget{Address: addr, Mailbox: "INBOX"})
				}
				seen["remote:"+addr] = true
			}
		} else {
			code := http.StatusServiceUnavailable
			message := "recipient lookup unavailable"
			if errors.Is(err, storage.ErrNoRecipients) {
				code = http.StatusBadRequest
				message = err.Error()
			}
			writeJSON(w, code, map[string]string{"error": message})
			return
		}
	}

	if req.SMIME != nil {
		protected, err := smime.Protect(raw, req.SMIME, from, all)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		raw = protected
		if int64(len(raw)) > s.mailLimits(r, user)["message_bytes"] {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "the S/MIME message exceeds the server limit"})
			return
		}
	}

	// Both the authenticated sender and mailbox owner retain a Sent copy.
	sentOwners := []*storage.User{user}
	if owner.ID != user.ID {
		sentOwners = append(sentOwners, owner)
	}
	if req.SendAt != nil {
		for _, sentOwner := range sentOwners {
			scheduledTargets = append(scheduledTargets, storage.ScheduledMailTarget{Address: sentOwner.Email, UserID: sentOwner.ID, Mailbox: "Sent"})
		}
		id, err := s.store.QueueScheduledMail(r.Context(), storage.ScheduledMail{
			UserID: user.ID, Sender: from, SenderUserID: owner.ID, SenderMode: req.SenderMode, MessageID: msgid, Subject: req.Subject, SendAt: req.SendAt.UTC(),
		}, scheduledTargets, raw)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "scheduled mail unavailable"})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "scheduled", "id": id, "send_at": req.SendAt.UTC()})
		return
	}

	for _, sentOwner := range sentOwners {
		sentPath, _ := s.ms.EnsureFolder(sentOwner.Email, "Sent")
		sentMB, err := s.store.EnsureMailbox(r.Context(), sentOwner.ID, "Sent", sentPath)
		if err == nil {
			if rel, size, derr := s.ms.Deliver(sentOwner.Email, "Sent", raw); derr == nil {
				sm := &storage.Message{
					MailboxID: sentMB.ID, Size: size, Flags: `\Seen`,
					InternalDate: time.Now().UTC(), FilePath: rel, MessageID: msgid,
				}
				mailsearch.ApplyHeaders(sm, raw)
				if inserted, ierr := s.store.InsertMessage(r.Context(), sm); ierr == nil {
					_ = mailsearch.Index(r.Context(), s.store, inserted.ID, raw)
				}
			}
		}

	}

	logUser := *user
	logUser.Email = from
	for _, rcpt := range local {
		ru, err := s.store.ResolveRecipient(r.Context(), rcpt)
		if err != nil {
			s.writeMailLog(r.Context(), &logUser, "failed", "inbound", rcpt, msgid, int64(len(raw)), err.Error())
			continue
		}
		root := s.ms.UserRoot(ru.Email)
		mb, err := s.store.EnsureMailbox(r.Context(), ru.ID, "INBOX", root)
		if err != nil {
			s.writeMailLog(r.Context(), &logUser, "failed", "inbound", rcpt, msgid, int64(len(raw)), err.Error())
			continue
		}
		if rel, size, derr := s.ms.Deliver(ru.Email, "INBOX", raw); derr == nil {
			im := &storage.Message{
				MailboxID: mb.ID, Size: size, Flags: "",
				InternalDate: time.Now().UTC(), FilePath: rel, MessageID: msgid,
			}
			mailsearch.ApplyHeaders(im, raw)
			if inserted, ierr := s.store.InsertMessage(r.Context(), im); ierr == nil {
				_ = mailsearch.Index(r.Context(), s.store, inserted.ID, raw)
				if s.notify != nil {
					s.notify.PublishMail(ru.ID, "INBOX", req.Subject, from)
				}
			}
			s.writeMailLog(r.Context(), &logUser, "delivered", "inbound", rcpt, msgid, size, "web")
		} else {
			s.writeMailLog(r.Context(), &logUser, "failed", "inbound", rcpt, msgid, int64(len(raw)), derr.Error())
		}
	}
	for _, rcpt := range remote {
		_, err := s.store.EnqueueOutbound(r.Context(), &storage.OutboundItem{
			EnvelopeFrom: from,
			EnvelopeTo:   rcpt,
			MessageID:    msgid,
			Data:         raw,
			MaxAttempts:  8,
		})
		if err != nil {
			s.writeMailLog(r.Context(), &logUser, "failed", "outbound", rcpt, msgid, int64(len(raw)), err.Error())
			continue
		}
		s.writeMailLog(r.Context(), &logUser, "queued", "outbound", rcpt, msgid, int64(len(raw)), "web")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "accepted", "message_id": msgid,
		"local": len(local), "remote": len(remote),
	})
}

// writeMailLog records a searchable admin mail-log line (best-effort).
func (s *Server) writeMailLog(ctx context.Context, user *storage.User, event, direction, rcpt, msgid string, size int64, detail string) {
	if s == nil || s.store == nil {
		return
	}
	from := ""
	tenantID := ""
	if user != nil {
		from = strings.ToLower(strings.TrimSpace(user.Email))
		tenantID = user.TenantID
	}
	domain := storage.DomainOfEmail(rcpt)
	if direction == "outbound" {
		domain = storage.DomainOfEmail(from)
	}
	if tenantID == "" && domain != "" {
		if d, err := s.store.ResolveMailDomain(ctx, domain); err == nil && d != nil {
			tenantID = d.TenantID
		}
	}
	if len(detail) > 500 {
		detail = detail[:500]
	}
	e := &storage.MailLogEntry{
		TenantID:  tenantID,
		Domain:    domain,
		Event:     event,
		Direction: direction,
		Peer:      "web",
		MailFrom:  from,
		RcptTo:    strings.ToLower(strings.TrimSpace(rcpt)),
		MessageID: msgid,
		Size:      size,
		Detail:    detail,
	}
	if s.siem != nil {
		s.siem.EmitMail(e.Event, e.Direction, e.Peer, e.MailFrom, e.RcptTo, e.MessageID, e.Detail, e.Size)
	}
	go func() {
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.store.InsertMailLog(c, e); err != nil && s.log != nil {
			s.log.Warn("mail log write failed", "err", err)
		}
	}()
}

type msgHdr struct {
	Subject, From, To, Cc, Date string
}

func (s *Server) parseMsgHeaders(filePath string) msgHdr {
	h := msgHdr{Subject: "(no subject)"}
	if s.ms == nil || filePath == "" {
		return h
	}
	data, err := s.ms.Read(filePath)
	if err != nil {
		return h
	}
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return h
	}
	if v := strings.TrimSpace(m.Header.Get("Subject")); v != "" {
		h.Subject = mailsearch.DecodeHeader(v)
	}
	h.From = mailsearch.DecodeHeader(m.Header.Get("From"))
	h.To = mailsearch.DecodeHeader(m.Header.Get("To"))
	h.Cc = mailsearch.DecodeHeader(m.Header.Get("Cc"))
	h.Date = m.Header.Get("Date")
	return h
}

type parsedMsg struct {
	Subject, From, Sender, To, Cc, Date, Text, HTML, ReplyTo string
	Attachments                                              []mailAttachment
	SMIME                                                    *smime.Info
}

func normalizeAddrs(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, a := range in {
		a = strings.ToLower(strings.TrimSpace(a))
		a = strings.Trim(a, "<>")
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}

func buildOutgoingMIME(fromEmail, fromName string, to, cc, bcc []string, subject, text, html, msgid string) []byte {
	return mailcompose.BuildMessage(fromEmail, fromName, to, cc, bcc, subject, text, html, msgid)
}
