// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/mailsearch"
	"github.com/tayga/tms/internal/storage"
)

const (
	mapiMaxDraftBytes     = 96 << 10
	mapiMaxDraftHandles   = 8
	mapiMaxRecipients     = 100
	mapiInvalidRecipients = 0x80040607
	mapiMessageChanged    = 0x80040109
)

// An IMAP keyword carries the report type through a move without relying
// on a localized subject or treating an arbitrary header as authoritative.
const mapiNDRKeyword = "$TaygaNDR"
const mapiNDRClass = "REPORT.IPM.Note.NDR"

type mapiDraft struct {
	ndr                                         bool
	id, subject, prefix, normalized, text, html string
	from, fromSMTP, fromType                    string
	created                                     time.Time
	recipients                                  map[uint32]mapiRecipient
	resetRecipients                             bool
	rejectedRows                                map[uint32]bool // IDs discarded by an atomic ModifyRecipients failure
	attachments                                 map[int]messageAttachment
	nextAttachment                              int
	stored                                      *storage.Message
	codePage                                    uint16
	sentCopy, deleteAfter, readOnly, submitted  bool
	importOnly                                  bool // append-only local or offline copy, never a transport submission
}

type mapiRecipient struct {
	kind           byte
	address        mail.Address
	otherTransport bool
	localEX        bool
}

type mapiDraftEffect struct {
	handle   uint32
	object   mapiObject
	submit   bool
	readOnly bool
}

type mapiWriteEffect struct {
	offset, length int
	apply          func(context.Context) uint32
	answer         []byte
	logOperation   int
}

type mapiDraftStore interface {
	ReplaceDraftRevision(context.Context, *storage.Message, *storage.Message, string) error
	DeleteDraftRevision(context.Context, *storage.Message) error
}

func (b *mapiROPBatch) createDraft(ctx context.Context, r *mapiReader, parent mapiObject, now time.Time) []byte {
	output, codePage, folder, associated := int(r.number(1)), uint16(r.number(2)), r.number(8), r.number(1)
	if trace := traceRequestFromContext(ctx); !r.bad && b.tree != nil && trace != nil && len(trace.MAPIMessageCreates) < 8 {
		role := b.propertyObjectRole(mapiObject{kind: mapiFolderObject, folder: folder})
		trace.MAPIMessageCreates = append(trace.MAPIMessageCreates, fmt.Sprintf("%s:associated=%d", role, associated))
		// Log only storage categories, never names, IDs or message data.
		target := b.tree.folders[folder]
		category := "virtual"
		switch {
		case parent.kind == mapiFolderObject && parent.folder != folder:
			category = "parent_mismatch"
		case target.fid == 0:
			category = "missing"
		case target.shared:
			category = "shared"
		case target.folderType == mapiSearchFolder:
			category = "search"
		case b.tree.privateContents(folder):
			category = "private_metadata"
		case target.kind != kindMail:
			category = "collection"
		case b.draftFolder(folder):
			category = "draft"
		case target.mailbox != "":
			category = "mail"
		}
		trace.MAPICreateTargets = append(trace.MAPICreateTargets, category)
	}
	if parent.kind != mapiLogonObject && parent.kind != mapiFolderObject {
		return mapiROPResult(ropCreateMessage, output, mapiInvalidObject)
	}
	if parent.kind == mapiFolderObject && parent.folder != folder {
		return mapiROPResult(ropCreateMessage, output, mapiAccessDenied)
	}
	if associated != 0 {
		if associated != 1 {
			return mapiROPResult(ropCreateMessage, output, mapiInvalidParameter)
		}
		return b.createPropertyItem(ctx, output, parent.logon, folder, false)
	}
	if b.tree.privateContents(folder) {
		return b.createPropertyItem(ctx, output, parent.logon, folder, true)
	}
	if collection := b.tree.folders[folder]; collection.kind != kindMail {
		return b.createPIM(ctx, output, parent.logon, collection)
	}
	// Outlook creates ordinary local synchronization records via
	// CreateMessage as well as importing offline copies via ICS. Allow
	// only a new, non-submittable item in an existing private child folder.
	appendOnly := b.appendFolder(b.tree.folders[folder]) && !slices.Contains(b.tree.special[:], folder)
	if b.mail == nil || (!b.draftFolder(folder) && !appendOnly) {
		return mapiROPResult(ropCreateMessage, output, mapiAccessDenied)
	}
	draft := &mapiDraft{id: storage.NewID(), created: now.UTC(), codePage: codePage, importOnly: appendOnly}
	object := mapiObject{kind: mapiDraftObject, logon: parent.logon, folder: folder, draft: draft}
	status := b.addDraftHandle(output, object)
	out := mapiROPResult(ropCreateMessage, output, status)
	if status == 0 {
		out = append(out, 0) // The MID becomes visible after the first save.
	}
	return out
}

func (b *mapiROPBatch) draftFolder(fid uint64) bool {
	return fid == b.tree.drafts || fid == b.tree.special[5]
}

func (b *mapiROPBatch) addDraftHandle(output int, object mapiObject) uint32 {
	count := 0
	for _, current := range b.handles {
		if current.kind == mapiDraftObject {
			count++
		}
	}
	if count >= mapiMaxDraftHandles || !b.fitsDraft(0, object.draft) {
		return mapiOutOfMemory
	}
	return b.addHandle(output, object)
}

func (b *mapiROPBatch) fitsDraft(handle uint32, draft *mapiDraft) bool {
	return draft.size()+b.draftMemory(handle) <= mapiMaxDraftBytes
}

func (b *mapiROPBatch) draftMemory(except uint32) int {
	size := 0
	counted := map[*mapiDraftStream]bool{b.handles[except].stream: true}
	for id, object := range b.handles {
		if id == except {
			continue
		}
		if object.kind == mapiDraftObject {
			size += object.draft.size()
		} else if object.associated != nil {
			size += object.associated.size()
		} else if object.pimEdit != nil {
			size += object.pimEdit.size()
		} else if object.outAttachment != nil {
			size += object.outAttachment.size()
		} else if object.stream != nil && !counted[object.stream] {
			counted[object.stream] = true
			size += len(object.stream.data)
		}
	}
	return size
}

func (d *mapiDraft) size() int {
	size := len(d.subject) + len(d.prefix) + len(d.normalized) + len(d.text) + len(d.html) +
		len(d.from) + len(d.fromSMTP) + len(d.fromType)
	for _, recipient := range d.recipients {
		size += len(recipient.address.Address) + len(recipient.address.Name)
	}
	for _, file := range d.attachments {
		size += len(file.Name) + len(file.ContentType) + len(file.ContentID) + len(file.Data)
	}
	return size
}

func (d *mapiDraft) invalidRecipients() bool {
	return d.resetRecipients || len(d.rejectedRows) != 0
}

func (b *mapiROPBatch) draftWritable(handle uint32, object mapiObject) bool {
	return object.kind == mapiDraftObject && !object.draft.readOnly && !object.draft.submitted && !b.pending[handle]
}

func (b *mapiROPBatch) deferDraftSave(ctx context.Context, r *mapiReader, logon byte, responseIndex int) []byte {
	input, flags := int(r.number(1)), r.number(1)
	if input >= len(b.indices)/4 {
		r.bad = true
		return nil
	}
	handle := binary.LittleEndian.Uint32(b.indices[input*4:])
	object := b.handles[handle]
	if object.logon == logon && object.associated != nil {
		return b.saveAssociated(responseIndex, input, handle, object, flags&3 == 1)
	}
	if object.logon == logon && object.kind == mapiPIMObject {
		return b.deferPIMSave(ctx, responseIndex, input, handle, object)
	}
	if object.logon != logon || object.kind != mapiDraftObject {
		return mapiROPResult(ropSaveChangesMessage, responseIndex, mapiInvalidObject)
	}
	if !b.draftWritable(handle, object) {
		return mapiROPResult(ropSaveChangesMessage, responseIndex, mapiAccessDenied)
	}
	if b.hasUncommittedDraftStream(handle) || b.hasUncommittedAttachments(handle) {
		return mapiROPResult(ropSaveChangesMessage, responseIndex, mapiAccessDenied)
	}
	if object.draft.invalidRecipients() {
		return mapiROPResult(ropSaveChangesMessage, responseIndex, mapiInvalidRecipients)
	}
	if object.draft.importOnly {
		return b.savePrivateCopy(responseIndex, input, handle, object)
	}
	readOnly := flags&0x01 != 0 && flags&0x02 == 0
	b.queueDraft(mapiDraftEffect{handle: handle, object: object, readOnly: readOnly})
	if readOnly {
		b.blockDraft(handle)
	}
	out := append(mapiROPResult(ropSaveChangesMessage, responseIndex, 0), byte(input))
	return binary.LittleEndian.AppendUint64(out, b.objectMessageID(object, object.draft.id))
}

// Assign the MID only when Execute has validated the entire batch. The
// import receipt commits the change number and the message atomically.
func (b *mapiROPBatch) savePrivateCopy(index, input int, handle uint32, object mapiObject) []byte {
	replicas, ok := b.store.(mapiReplicaStore)
	versions, hasVersions := b.store.(mapiLineageStore)
	if !ok || !hasVersions {
		return mapiROPResult(ropSaveChangesMessage, index, mapiNotSupported)
	}
	b.blockDraft(handle)
	scope := mapiSyncScope(mapiSyncContents, object.folder)
	receipt := object.imported
	if receipt == nil {
		receipt = &mapiImport{scope: scope}
		object.imported = receipt
		b.handles[handle] = object
	} else if receipt.create == nil || receipt.scope != scope || receipt.create.Scope != scope ||
		receipt.create.User != b.user.ID || receipt.create.Kind != "message" || receipt.create.ID != object.draft.id {
		return mapiROPResult(ropSaveChangesMessage, index, mapiInvalidObject)
	}
	if b.pendingSaves == nil {
		b.pendingSaves = make(map[*mapiImport]*mapiSaveResult)
	}
	saved := &mapiSaveResult{}
	b.pendingSaves[receipt] = saved
	answer := binary.LittleEndian.AppendUint64(append(mapiROPResult(ropSaveChangesMessage, index, 0), byte(input)), 0)
	b.effects = append(b.effects, mapiWriteEffect{answer: answer, apply: func(ctx context.Context) (status uint32) {
		defer func() { saved.status = status }()
		// Online CreateMessage needs an ID. ICS already supplied one, along
		// with its predecessor list and the collector to acknowledge.
		if receipt.create == nil {
			key, err := replicas.ReserveMAPIReplicaIDs(ctx, b.user.ID, 1)
			if err != nil || key == 0 {
				return mapiCallFailed
			}
			receipt.create = &storage.MAPIReplicaImport{User: b.user.ID, Kind: "message", ID: object.draft.id, Scope: scope, Key: key, Read: true, Lineage: []byte{}}
		}
		key := receipt.create.Key
		if code := b.commitDraft(ctx, mapiDraftEffect{handle: handle, object: object, readOnly: true}); code != 0 {
			return code
		}
		saved.key = key
		binary.LittleEndian.PutUint64(answer[7:], mapiReplicaID(key))
		// A failure to read back the key must not turn a committed append
		// into a failed save that the client would retry.
		record := b.revisions[handle]
		if current, err := versions.MAPISyncObserved(ctx, b.user.ID, scope, key); err == nil && record != nil &&
			current.ID == object.draft.id && current.Revision == storage.MAPIMessageRevision(record) {
			saved.counter = current.Counter
		}
		return 0
	}})
	return answer
}

func (b *mapiROPBatch) deferDraftSubmit(ctx context.Context, r *mapiReader, op byte, handle uint32, index int, object mapiObject) []byte {
	var flags uint64
	if op == ropSubmitMessage {
		flags = r.number(1)
	}
	reply := func(status uint32) []byte {
		out := mapiROPResult(op, index, status)
		if status == 0 && op == ropTransportSend {
			out = append(out, 1) // NoPropertiesReturned
		}
		return out
	}
	if object.kind != mapiDraftObject {
		return reply(mapiInvalidObject)
	}
	if object.draft.importOnly || object.imported != nil {
		return reply(mapiAccessDenied)
	}
	if flags&^uint64(1) != 0 || b.sender == nil || b.sender.submit == nil {
		return reply(mapiNotSupported)
	}
	if object.draft.submitted {
		return reply(0)
	}
	if !b.draftWritable(handle, object) {
		return reply(mapiAccessDenied)
	}
	if b.hasUncommittedDraftStream(handle) || b.hasUncommittedAttachments(handle) {
		return reply(mapiAccessDenied)
	}
	// Do not hand off stale addresses after a failed recipient update,
	// or resend to recipients handled by another transport.
	if object.draft.invalidRecipients() {
		return reply(mapiInvalidRecipients)
	}
	envelope := *object.draft
	envelope.recipients = maps.Clone(envelope.recipients)
	direct := op == ropTransportSend && object.folder == b.tree.special[5] && envelope.stored == nil && len(envelope.recipients) == 1
	delivered, reserved, handoff := 0, 0, false
	for id, entry := range envelope.recipients {
		switch {
		case entry.kind&0x80 != 0:
			delivered++
			delete(envelope.recipients, id)
		case entry.otherTransport:
			reserved++
			// A direct EX handoff can already carry the spooler's R bit.
			// Never apply it to SMTP rows, saved drafts, a different batch,
			// a mixed envelope, or an explicitly assigned provider.
			if direct && entry.localEX && b.directEX[handle] == entry.address.Address {
				handoff = true
			} else {
				delete(envelope.recipients, id)
			}
		}
	}
	if trace := traceRequestFromContext(ctx); trace != nil && len(trace.MAPITransportRows) < 8 {
		trace.MAPITransportRows = append(trace.MAPITransportRows, fmt.Sprintf("op=%02x total=%d delivered=%d reserved=%d local=%t eligible=%d", op, len(object.draft.recipients), delivered, reserved, handoff, len(envelope.recipients)))
	}
	object.draft = &envelope
	if len(object.draft.recipients) == 0 {
		return reply(mapiInvalidRecipients)
	}
	b.blockDraft(handle)
	b.queueDraft(mapiDraftEffect{handle: handle, object: object, submit: true})
	return reply(0)
}

func (b *mapiROPBatch) blockDraft(handle uint32) {
	if b.pending == nil {
		b.pending = make(map[uint32]bool)
	}
	b.pending[handle] = true
}

func (d *mapiDraft) wireSubject() string {
	if d.subject != "" {
		return d.subject
	}
	return d.prefix + d.normalized
}

func (d *mapiDraft) internetID() string {
	return "<" + d.id + "@flowsync>"
}

func (d *mapiDraft) encode(actor, from *storage.User, onBehalf bool) ([]byte, error) {
	var out bytes.Buffer
	fmt.Fprintf(&out, "From: %s\r\n", (&mail.Address{Address: from.Email}).String())
	if onBehalf {
		fmt.Fprintf(&out, "Sender: %s\r\n", (&mail.Address{Address: actor.Email}).String())
	}
	subject := strings.NewReplacer("\r", " ", "\n", " ").Replace(d.wireSubject())
	fmt.Fprintf(&out, "Subject: %s\r\nDate: %s\r\nMessage-ID: %s\r\nMIME-Version: 1.0\r\n",
		mime.QEncoding.Encode("utf-8", subject), d.created.Format(time.RFC1123Z), d.internetID())
	var addresses [3][]string
	for _, id := range slices.Sorted(maps.Keys(d.recipients)) {
		recipient := d.recipients[id]
		index := (recipient.kind & 0x0f) - 1
		addresses[index] = append(addresses[index], recipient.address.String())
	}
	for i, field := range []string{"To", "Cc", "Bcc"} {
		if len(addresses[i]) != 0 {
			fmt.Fprintf(&out, "%s: %s\r\n", field, strings.Join(addresses[i], ", "))
		}
	}
	headers, body, err := d.encodeBody()
	if err != nil {
		return nil, err
	}
	if len(d.attachments) == 0 {
		for _, key := range slices.Sorted(maps.Keys(headers)) {
			fmt.Fprintf(&out, "%s: %s\r\n", key, headers.Get(key))
		}
		out.WriteString("\r\n")
		out.Write(body)
		return out.Bytes(), nil
	}
	writer := multipart.NewWriter(&out)
	if err := writer.SetBoundary("tayga-files-" + d.id); err != nil {
		return nil, err
	}
	fmt.Fprintf(&out, "Content-Type: multipart/mixed; boundary=%q\r\n\r\n", writer.Boundary())
	bodyPart, err := writer.CreatePart(headers)
	if err != nil {
		return nil, err
	}
	if _, err := bodyPart.Write(body); err != nil {
		return nil, err
	}
	for _, id := range slices.Sorted(maps.Keys(d.attachments)) {
		if err := writeMAPIMIMEAttachment(writer, d.attachments[id]); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (d *mapiDraft) encodeBody() (textproto.MIMEHeader, []byte, error) {
	var out bytes.Buffer
	if d.text != "" && d.html != "" {
		writer := multipart.NewWriter(&out)
		if err := writer.SetBoundary("tayga-" + d.id); err != nil {
			return nil, nil, err
		}
		for _, part := range []struct{ kind, body string }{{"text/plain", d.text}, {"text/html", d.html}} {
			headers := textproto.MIMEHeader{
				"Content-Type":              {part.kind + "; charset=utf-8"},
				"Content-Transfer-Encoding": {"quoted-printable"},
			}
			stream, err := writer.CreatePart(headers)
			if err != nil {
				return nil, nil, err
			}
			if err := writeMAPIQuotedPrintable(stream, part.body); err != nil {
				return nil, nil, err
			}
		}
		if err := writer.Close(); err != nil {
			return nil, nil, err
		}
		return textproto.MIMEHeader{"Content-Type": {fmt.Sprintf("multipart/alternative; boundary=%q", writer.Boundary())}}, out.Bytes(), nil
	}
	kind, body := "text/plain", d.text
	if d.html != "" {
		kind, body = "text/html", d.html
	}
	err := writeMAPIQuotedPrintable(&out, body)
	return textproto.MIMEHeader{"Content-Type": {kind + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}}, out.Bytes(), err
}

func writeMAPIQuotedPrintable(dst io.Writer, body string) error {
	qp := quotedprintable.NewWriter(dst)
	if _, err := qp.Write([]byte(body)); err != nil {
		return err
	}
	return qp.Close()
}

func writeMAPIMIMEAttachment(writer *multipart.Writer, file messageAttachment) error {
	headers := textproto.MIMEHeader{
		"Content-Type":              {file.ContentType},
		"Content-Disposition":       {mime.FormatMediaType("attachment", map[string]string{"filename": file.Name})},
		"Content-Transfer-Encoding": {"base64"},
	}
	part, err := writer.CreatePart(headers)
	if err != nil {
		return err
	}
	// 57 bytes encode to one 76-character MIME line.
	for start := 0; start < len(file.Data); start += 57 {
		var line [78]byte
		chunk := file.Data[start:min(start+57, len(file.Data))]
		encoded := base64.StdEncoding.EncodedLen(len(chunk))
		base64.StdEncoding.Encode(line[:encoded], chunk)
		copy(line[encoded:], "\r\n")
		if _, err := part.Write(line[:encoded+2]); err != nil {
			return err
		}
	}
	return nil
}

func (b *mapiROPBatch) queueDraft(effect mapiDraftEffect) {
	b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) uint32 {
		return b.commitDraft(ctx, effect)
	}})
}

func (b *mapiROPBatch) commitWrites(ctx context.Context, response []byte) []byte {
	if len(b.effects) == 0 {
		return response
	}
	// Execute has now parsed the entire request and fits in MaxRopOut. Only
	// now can a Save or Submit touch durable mail or the SMTP queue.
	// Complete the handoff receipt even if the client drops its HTTP connection.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer cancel()
	out := make([]byte, 0, len(response))
	previous := 0
	b.revisions = make(map[uint32]*storage.Message)
	for _, effect := range b.effects {
		out = append(out, response[previous:effect.offset]...)
		result := response[effect.offset : effect.offset+effect.length]
		if status := effect.apply(ctx); status != 0 {
			if trace, _ := ctx.Value(traceKey{}).(*requestTrace); trace != nil && effect.logOperation != 0 {
				trace.MAPIOperations[effect.logOperation-1] = fmt.Sprintf("0x%02x:0x%08x", result[0], status)
			}
			out = append(out, mapiROPResult(result[0], int(result[1]), status)...)
			switch result[0] {
			case ropDeleteFolder, ropDeleteMessages, ropMoveCopyMessages, ropMoveFolder, ropCopyFolder, ropEmptyFolder, ropSetReadFlags, ropHardDeleteMessages, ropHardDeleteMessagesAndSubfolders:
				if len(effect.answer) > 6 {
					out = append(out, effect.answer[6])
				} else {
					out = append(out, 0)
				}
			}
		} else if effect.answer != nil {
			out = append(out, effect.answer...)
		} else {
			out = append(out, result...)
		}
		previous = effect.offset + effect.length
	}
	return append(out, response[previous:]...)
}

func (b *mapiROPBatch) commitDraft(ctx context.Context, effect mapiDraftEffect) uint32 {
	draft := effect.object.draft
	if draft.importOnly && (effect.submit || effect.object.imported == nil || effect.object.imported.create == nil) {
		return mapiAccessDenied
	}
	if imported := effect.object.imported; imported != nil {
		lock := b.syncLock()
		lock.Lock()
		defer lock.Unlock()
		if effect.submit {
			return mapiAccessDenied
		}
		folder := b.tree.folders[effect.object.folder]
		if imported.create != nil {
			if status := b.checkReplicaCreate(ctx, imported.create); status != 0 {
				return status
			}
		} else if imported.conflict {
			if b.syncConflictExists(ctx, folder, draft.id) {
				return mapiSyncIgnore
			}
			copy := *draft
			copy.subject = mapiConflictPrefix + draft.subject
			draft = &copy
		} else {
			msg, err := b.store.GetMessageByID(ctx, draft.id)
			if err != nil || storage.MAPIMessageRevision(msg) != imported.before.Revision {
				return mapiSyncConflict
			}
		}
	}
	before := b.revisions[effect.handle]
	if before == nil {
		before = draft.stored
	}
	owner, onBehalf, err := b.draftSender(ctx, draft)
	if errors.Is(err, storage.ErrUnauthorized) || errors.Is(err, storage.ErrNotFound) {
		return mapiAccessDenied
	}
	if err != nil {
		return mapiCallFailed
	}
	raw, err := draft.encode(b.user, owner, onBehalf)
	if err != nil {
		return mapiCallFailed
	}
	saved, err := b.persistDraft(b.withSyncImport(ctx, effect.object), effect.object.folder, draft, before, raw)
	if errors.Is(err, storage.ErrMessageChanged) {
		return mapiMessageChanged
	}
	if err != nil {
		return mapiCallFailed
	}
	if receipt := effect.object.imported; receipt != nil && receipt.create != nil {
		if b.cachedMessages == nil {
			b.cachedMessages = make(map[string]uint64)
		}
		b.cachedMessages[saved.ID] = receipt.create.Key
	}
	b.acknowledgeSyncImport(ctx, effect.object)
	b.revisions[effect.handle] = saved
	b.rememberMessage(effect.object.folder, saved)
	current := b.handles[effect.handle]
	if current.kind == mapiDraftObject {
		next := *current.draft
		next.stored, next.readOnly = saved, next.readOnly || effect.readOnly
		current.draft = &next
		current.imported = nil
		b.handles[effect.handle] = current
	}
	if !effect.submit {
		return 0
	}
	saveCopy := draft.sentCopy || !draft.deleteAfter
	if err := b.sender.send(ctx, b.user, "mapi-draft:"+draft.id, raw, saveCopy); err != nil {
		return mapiCallFailed
	}
	if fid := b.tree.special[6]; saveCopy && b.tree.folders[fid].mailbox == "" {
		if mailbox, err := b.store.GetMailbox(ctx, b.user.ID, "Sent"); err == nil && mailbox.UserID == b.user.ID {
			b.bindMailFolder(fid, mailbox.ID)
		}
	}
	store := b.store.(mapiDraftStore)
	if err := store.DeleteDraftRevision(ctx, saved); err == nil {
		_ = b.mail.Delete(saved.FilePath)
	} else if !errors.Is(err, storage.ErrMessageChanged) {
		return mapiCallFailed
	}
	if current.kind == mapiDraftObject {
		next := *current.draft
		next.submitted = true
		current.draft = &next
		b.handles[effect.handle] = current
	}
	return 0
}

func (b *mapiROPBatch) draftSender(ctx context.Context, draft *mapiDraft) (*storage.User, bool, error) {
	// Outlook can supply an Exchange system sender on a local failure
	// report. Store this non-submittable copy as its authenticated owner.
	if draft.importOnly && draft.ndr {
		return b.user, false, nil
	}
	address := strings.TrimSpace(draft.fromSMTP)
	if address == "" {
		address = strings.TrimSpace(draft.from)
		if draft.fromType == "EX" || strings.HasPrefix(strings.ToLower(address), strings.ToLower(mapiRecipientPrefix)) {
			id, ok := strings.CutPrefix(strings.ToLower(address), strings.ToLower(mapiRecipientPrefix))
			if _, err := uuid.Parse(id); !ok || err != nil {
				return nil, false, storage.ErrUnauthorized
			}
			owner, ok := mapiShareOwner(ctx, b.store, b.user, id)
			if !ok {
				return nil, false, storage.ErrUnauthorized
			}
			address = owner.Email
		} else if draft.fromType != "" && draft.fromType != "SMTP" {
			return nil, false, storage.ErrUnauthorized
		}
	}
	if address == "" || strings.EqualFold(address, b.user.Email) {
		return b.user, false, nil
	}
	owner, err := storage.AuthorizeMailSender(ctx, b.store, b.user.ID, address, "send_as")
	if err == nil {
		return owner, false, nil
	}
	if !errors.Is(err, storage.ErrUnauthorized) {
		return nil, false, err
	}
	owner, err = storage.AuthorizeMailSender(ctx, b.store, b.user.ID, address, "on_behalf")
	return owner, err == nil, err
}

func (b *mapiROPBatch) persistDraft(ctx context.Context, fid uint64, draft *mapiDraft, before *storage.Message, raw []byte) (*storage.Message, error) {
	store, ok := b.store.(mapiDraftStore)
	if !ok || b.mail == nil {
		return nil, storage.ErrUnauthorized
	}
	folder := b.tree.folders[fid]
	var mailbox *storage.Mailbox
	var err error
	if draft.importOnly {
		if before != nil || !b.appendFolder(folder) {
			return nil, storage.ErrUnauthorized
		}
		// Resolve the full path by ID at commit time, including nested
		// folders. A deleted destination must never be recreated.
		mailbox, err = b.store.GetMailboxByID(ctx, folder.mailbox)
		if err != nil {
			return nil, err
		}
		if mailbox.UserID != b.user.ID || mailbox.ID != folder.mailbox {
			return nil, storage.ErrUnauthorized
		}
	} else {
		if !b.draftFolder(fid) {
			return nil, storage.ErrUnauthorized
		}
		path, err := b.mail.EnsureFolder(b.user.Email, folder.name)
		if err != nil {
			return nil, err
		}
		mailbox, err = b.store.EnsureMailbox(ctx, b.user.ID, folder.name, path)
		if err != nil {
			return nil, err
		}
	}
	if before != nil {
		current, err := b.store.GetMessageByID(ctx, draft.id)
		if err != nil || current.MailboxID != mailbox.ID || current.FilePath != before.FilePath ||
			current.Archived || !storage.HasFlag(current.Flags, `\Draft`) {
			return nil, storage.ErrMessageChanged
		}
		before = current
		if previous, err := b.mail.Read(current.FilePath); err == nil && bytes.Equal(previous, raw) {
			return current, store.ReplaceDraftRevision(ctx, current, current, storage.MAPIMessageRevision(current))
		}
	}
	rel, size, err := b.mail.Deliver(b.user.Email, mailbox.Name, raw)
	if err != nil {
		return nil, err
	}
	record := &storage.Message{ID: draft.id, MailboxID: mailbox.ID, FilePath: rel, Size: size,
		Flags: `\Draft \Seen`, InternalDate: draft.created}
	if draft.importOnly {
		record.Flags = "\\Seen"
		if draft.ndr {
			record.Flags += " " + mapiNDRKeyword
		}
	}
	if before != nil {
		record.Flags, record.UID, record.CreatedAt = before.Flags, before.UID, before.CreatedAt
	}
	mailsearch.ApplyHeaders(record, raw)
	if before == nil {
		record, err = b.store.InsertMessage(ctx, record)
	} else {
		err = store.ReplaceDraftRevision(ctx, before, record, storage.MAPIMessageRevision(record))
	}
	if err != nil {
		_ = b.mail.Delete(rel)
		return nil, err
	}
	if folder.mailbox != mailbox.ID {
		b.bindMailFolder(fid, mailbox.ID)
	}
	if before != nil {
		_ = b.mail.Delete(before.FilePath)
	}
	_ = mailsearch.Index(ctx, b.store, record.ID, raw)
	return record, nil
}

func (b *mapiROPBatch) bindMailFolder(fid uint64, mailboxID string) {
	tree := *b.tree
	tree.folders = maps.Clone(tree.folders)
	folder := tree.folders[fid]
	folder.mailbox = mailboxID
	tree.folders[fid] = folder
	b.tree = &tree
}

func (b *mapiROPBatch) loadDraft(message *storage.Message, codePage uint16) (*mapiDraft, bool) {
	draft := &mapiDraft{id: message.ID, created: message.InternalDate.UTC(), codePage: codePage, stored: message}
	if message.Archived || !storage.HasFlag(message.Flags, `\Draft`) || message.MessageID != draft.internetID() {
		return nil, false
	}
	content := b.readBody(message)
	if content == nil || len(content.Attachments) > 32 {
		return nil, false
	}
	header, err := mail.ReadMessage(bytes.NewReader(content.MIME))
	if err != nil {
		return nil, false
	}
	draft.subject, draft.text, draft.html = content.Subject, content.Text, content.HTML
	if len(content.Attachments) > 0 {
		draft.attachments = make(map[int]messageAttachment, len(content.Attachments))
		for i, file := range content.Attachments {
			if file.Inline || strings.HasPrefix(file.ContentType, "message/") {
				return nil, false
			}
			draft.attachments[i] = file
		}
		draft.nextAttachment = len(content.Attachments)
	}
	if from, err := header.Header.AddressList("From"); err == nil && len(from) == 1 && !strings.EqualFold(from[0].Address, b.user.Email) {
		draft.fromSMTP = from[0].Address
	}
	draft.recipients = make(map[uint32]mapiRecipient)
	for kind, field := range []string{"To", "Cc", "Bcc"} {
		if header.Header.Get(field) == "" {
			continue
		}
		addresses, err := header.Header.AddressList(field)
		if err != nil || len(draft.recipients)+len(addresses) > mapiMaxRecipients {
			return nil, false
		}
		for _, address := range addresses {
			draft.recipients[uint32(len(draft.recipients))] = mapiRecipient{kind: byte(kind + 1), address: *address}
		}
	}
	return draft, true
}

func (b *mapiROPBatch) draftProperty(object mapiObject, tag uint32) []byte {
	draft := object.draft
	kind := uint16(tag)
	switch tag >> 16 {
	case 0x001a:
		if draft.ndr {
			return mapiTextProperty(kind, mapiNDRClass)
		}
		return mapiTextProperty(kind, "IPM.Note")
	case 0x0037:
		return mapiTextProperty(kind, draft.wireSubject())
	case 0x003d:
		return mapiTextProperty(kind, draft.prefix)
	case 0x0e1d:
		return mapiTextProperty(kind, draft.normalized)
	case 0x1035:
		return mapiTextProperty(kind, draft.internetID())
	case 0x0064:
		if draft.fromSMTP != "" || draft.fromType == "" {
			return mapiTextProperty(kind, "SMTP")
		}
		return mapiTextProperty(kind, draft.fromType)
	case 0x0065, 0x5d02:
		address := draft.fromSMTP
		if address == "" {
			address = draft.from
		}
		if address == "" {
			address = b.user.Email
		}
		return mapiTextProperty(kind, address)
	}
	switch tag {
	case 0x0e070003:
		if draft.submitted {
			return mapiWords(4)
		}
		flags := uint32(9)
		if draft.importOnly {
			flags = 1
		}
		if len(draft.attachments) > 0 {
			flags |= 0x10
		}
		return mapiWords(flags)
	case 0x0e1b000b:
		if len(draft.attachments) > 0 {
			return []byte{1}
		}
		return []byte{0}
	case 0x1000001f:
		if len(draft.text) <= 12<<10 {
			return mapiUnicode(nil, draft.text)
		}
	case 0x10130102:
		if draft.html != "" && len(draft.html) <= 12<<10 {
			return mapiBinaryProperty([]byte(draft.html))
		}
	case 0x67480014:
		return binary.LittleEndian.AppendUint64(nil, object.folder)
	case 0x674a0014:
		if draft.stored != nil {
			return binary.LittleEndian.AppendUint64(nil, b.objectMessageID(object, draft.id))
		}
	}
	return nil
}
