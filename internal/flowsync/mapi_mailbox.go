// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

const (
	mapiBadROP         = 0x000004b6
	mapiBufferSmall    = 0x0000047d
	mapiInvalidObject  = 0x000004b9
	mapiNotFound       = 0x8004010f
	mapiOutOfMemory    = 0x8007000e
	mapiAccessDenied   = 0x80070005
	mapiCallFailed     = 0x80004005
	mapiMaxHandles     = 256
	mapiUnusedHandle   = 0xffffffff
	mapiMaxColumns     = 256
	mapiMaxRows        = 128
	mapiMaxMessageRefs = 2048

	ropRelease               = 0x01
	ropOpenFolder            = 0x02
	ropOpenMessage           = 0x03
	ropGetHierarchyTable     = 0x04
	ropGetContentsTable      = 0x05
	ropCreateMessage         = 0x06
	ropGetTransportFolder    = 0x6d
	ropGetProperties         = 0x07
	ropSetProperties         = 0x0a
	ropSaveChangesMessage    = 0x0c
	ropRemoveRecipients      = 0x0d
	ropModifyRecipients      = 0x0e
	ropReadRecipients        = 0x0f
	ropSetColumns            = 0x12
	ropSortTable             = 0x13
	ropRestrict              = 0x14
	ropQueryRows             = 0x15
	ropFindRow               = 0x4f
	ropGetStatus             = 0x16
	ropQueryPosition         = 0x17
	ropSeekRowFractional     = 0x1a
	ropAbort                 = 0x38
	ropSeekRow               = 0x18
	ropSeekRowBookmark       = 0x19
	ropCreateBookmark        = 0x1b
	ropGetAttachmentTable    = 0x21
	ropOpenAttachment        = 0x22
	ropCreateAttachment      = 0x23
	ropDeleteAttachment      = 0x24
	ropSaveChangesAttachment = 0x25
	ropGetReceiveFolder      = 0x27
	ropOpenStream            = 0x2b
	ropReadStream            = 0x2c
	ropWriteStream           = 0x2d
	ropSeekStream            = 0x2e
	ropGetStreamSize         = 0x5e
	ropWriteAndCommitStream  = 0x90
	ropSetStreamSize         = 0x2f
	ropSubmitMessage         = 0x32
	ropTransportSend         = 0x4a
	ropGetPermissionsTable   = 0x3e
	ropGetRulesTable         = 0x3f
	ropModifyRules           = 0x41
	ropLongTermID            = 0x43
	ropGetAddressTypes       = 0x49
	ropExpandRow             = 0x59
	ropCollapseRow           = 0x5a
	ropCommitStream          = 0x5d
	ropNamesFromIDs          = 0x55
	ropIDsFromNames          = 0x56
	ropGetStoreState         = 0x7b
	ropGetCollapseState      = 0x6b
	ropSetCollapseState      = 0x6c
	ropResetTable            = 0x81
	ropFreeBookmark          = 0x89
	ropLogon                 = 0xfe
)

type mapiObjectKind uint8

const (
	mapiLogonObject mapiObjectKind = iota + 1
	mapiFolderObject
	mapiHierarchyObject
	mapiContentsObject
	mapiMessageObject
	mapiAttachmentTableObject
	mapiAttachmentObject
	mapiStreamObject
	mapiDraftObject
	mapiPIMObject
	mapiRulesTableObject
	mapiRuleObject
	mapiOutAttachmentObject
	mapiSyncObject
	mapiNotificationObjectKind
	mapiCategoryObject
	mapiAssociatedObject
	mapiCopyObject
	mapiPermissionsTableObject
	mapiPermissionObject
)

func (k mapiObjectKind) isTable() bool {
	return k == mapiHierarchyObject || k == mapiContentsObject || k == mapiAttachmentTableObject || k == mapiRulesTableObject || k == mapiPermissionsTableObject
}

type mapiFolder struct {
	fid, parent uint64
	name        string
	mailbox     string
	owner       string
	kind        collectionKind
	collection  string
	shared      bool
	folderType  byte
	plannedName string
}

type mapiFolderTree struct {
	folders  map[uint64]mapiFolder
	order    []uint64
	special  [13]uint64
	drafts   uint64
	defaults map[collectionKind]uint64
}

type mapiObject struct {
	spooler     bool
	fxVersion   [6]byte
	perUser     *mapiPerUserWrite
	destination *mapiFXDestination

	// Only the logon handle owns this bounded set. It is updated at commit,
	// never while decoding an unvalidated Execute.
	trashImports     map[uint64]uint64
	associated       *associatedEdit
	kind             mapiObjectKind
	logon            byte
	folder           uint64
	depth            bool
	empty            bool
	faiTable         bool
	columns          []uint32
	sort             []mapiSortKey
	restriction      *rowFilter
	categories       *mapiCategories
	category         *mapiCategory
	categoryExpanded bool
	categoryDepth    int
	position         int
	message          *storage.Message
	part             int
	tag              uint32
	draft            *mapiDraft
	stream           *mapiDraftStream
	pim              *mapiPIMRecord
	pimID            string
	pimEdit          *mapiPIMEdit
	permission       *mapiPermission
	includeFreeBusy  bool
	rule             inboxRule
	attachmentParent uint32
	outAttachment    *mapiOutAttachment
	sync             *mapiSyncContext
	copySource       *mapiFastFragment
	imported         *mapiImport
	notification     *mapiNotificationRegistration
}

type mapiMessageRef struct {
	folder uint64
	id     string
}

type mapiMailboxSession struct {
	locks      *lockSession
	tree       *mapiFolderTree
	handles    map[uint32]mapiObject
	messages   map[uint64]mapiMessageRef
	nextHandle uint32
}

type mapiROPBatch struct {
	notificationHub *mapiHTTP
	names           *mapiNameTable
	mapiMailboxSession
	store           storage.Driver
	user            *storage.User
	indices         []byte
	maxReply        int
	mail            *mailstore.Store
	sender          *mailSubmission
	body            *messageContent
	bodyID          string
	bodyReads       int
	bodyText        []byte
	bodyHTML        []byte
	effects         []mapiWriteEffect
	revisions       map[uint32]*storage.Message
	pending         map[uint32]bool
	directEX        map[uint32]string
	pendingSaves    map[*mapiImport]*mapiSaveResult
	visible         map[uint64]bool
	pimIDs          map[uint64][]string
	pimVersions     map[uint32]string
	cachedMessages  map[string]uint64
	folderEdits     map[uint64]map[uint32][]byte
	creatingFolders bool
}

func (s *mapiMailboxSession) execute(ctx context.Context, store storage.Driver, mail *mailstore.Store, sender *mailSubmission, user *storage.User, input []byte, maxOutput uint32, now time.Time, notifier *mapiNotifications) []byte {
	s.beginStreamActivity(now, user)
	defer s.endStreamActivity()
	if len(input) == 0 {
		if notifier != nil && maxOutput >= mapiRPCHeaderSize+2 {
			batch := mapiROPBatch{mapiMailboxSession: *s, store: store, user: user}
			payload := notifier.drain(ctx, &batch, make([]byte, 2), int(min(maxOutput, mapiRPCMaxPayload+mapiRPCHeaderSize))-mapiRPCHeaderSize)
			if len(payload) > 2 {
				return mapiExecuteResponse(payload, nil)
			}
		}
		return mapiWords(0, 0, 0, 0, 0)
	}
	payload, ok := mapiUnpackRPC(input)
	if !ok || len(payload) < 2 {
		return mapiWords(mapiBadROP, 0)
	}
	ropEnd := int(binary.LittleEndian.Uint16(payload))
	if ropEnd < 2 || ropEnd > len(payload) || (len(payload)-ropEnd)%4 != 0 || (len(payload)-ropEnd)/4 > mapiMaxHandles {
		return mapiWords(mapiBadROP, 0)
	}
	if maxOutput < uint32(mapiRPCHeaderSize+2+len(payload)-ropEnd) {
		return mapiWords(mapiBufferSmall, 0)
	}

	// Copy mutable state. A malformed batch or too-small response must not
	// consume cursors, lose handles, or partially commit a subsequent logon.
	next := *s
	next.handles = maps.Clone(s.handles)
	next.messages = maps.Clone(s.messages)
	batch := mapiROPBatch{
		mapiMailboxSession: next, store: store, mail: mail, sender: sender, user: user,
		indices:  bytes.Clone(payload[ropEnd:]),
		maxReply: int(min(maxOutput, mapiRPCMaxPayload+mapiRPCHeaderSize)) - mapiRPCHeaderSize - len(payload[ropEnd:]),
	}
	if notifier != nil {
		batch.notificationHub = notifier.hub
	}
	if err := batch.loadReplicaMessages(ctx); err != nil {
		return mapiWords(mapiCallFailed, 0)
	}
	locksCommitted := false
	defer func() {
		if !locksCommitted {
			batch.finishLocks(false)
		}
	}()
	request := mapiReader{data: payload[2:ropEnd]}
	response := make([]byte, 2)
	for operations := 0; len(request.data) != 0; operations++ {
		if operations >= 128 || ctx.Err() != nil {
			return mapiWords(mapiCallFailed, 0)
		}
		effects := len(batch.effects)
		op := request.data[0]
		result, status := batch.operation(ctx, &request, now, batch.maxReply-len(response))
		var logOperation int
		if trace, _ := ctx.Value(traceKey{}).(*requestTrace); trace != nil && (trace.diagnostics != nil || len(trace.MAPIOperations) < 16) {
			switch {
			case request.bad:
				trace.MAPIOperations = append(trace.MAPIOperations, fmt.Sprintf("0x%02x:invalid", op))
			case status != 0:
				trace.MAPIOperations = append(trace.MAPIOperations, fmt.Sprintf("0x%02x:0x%08x", op, status))
			case len(result) >= 6 && (result[0] == op || op == ropGetMessageStatus && result[0] == ropSetMessageStatus):
				trace.MAPIOperations = append(trace.MAPIOperations, fmt.Sprintf("0x%02x:0x%08x", op, binary.LittleEndian.Uint32(result[2:6])))
			default:
				trace.MAPIOperations = append(trace.MAPIOperations, fmt.Sprintf("0x%02x", op))
			}
			logOperation = len(trace.MAPIOperations)
		}
		if request.bad {
			return mapiWords(mapiBadROP, 0)
		}
		if status != 0 {
			return mapiWords(status, 0)
		}
		if len(result) > batch.maxReply-len(response) {
			return mapiWords(mapiBufferSmall, 0)
		}
		if len(batch.effects) != effects {
			effect := &batch.effects[effects]
			effect.offset, effect.length = len(response), len(result)
			effect.logOperation = logOperation
		}
		response = append(response, result...)
	}
	if batch.names != nil && len(batch.names.pending) > 0 {
		if err := store.(mapiNameStore).RegisterMAPINames(ctx, user.ID, batch.names.pending); err != nil {
			return mapiWords(mapiCallFailed, 0)
		}
	}
	batch.finishLocks(true)
	locksCommitted = true
	response = batch.commitWrites(ctx, response)
	if notifier != nil {
		response = notifier.drain(ctx, &batch, response, batch.maxReply)
	}
	*s = batch.mapiMailboxSession
	return mapiExecuteResponse(response, batch.indices)
}

func mapiExecuteResponse(response, indices []byte) []byte {
	binary.LittleEndian.PutUint16(response, uint16(len(response)))
	response = mapiPackRPC(append(response, indices...))
	out := append(mapiWords(0, 0, 0, uint32(len(response))), response...)
	return binary.LittleEndian.AppendUint32(out, 0)
}

func (b *mapiROPBatch) operation(ctx context.Context, r *mapiReader, now time.Time, budget int) ([]byte, uint32) {
	op := byte(r.number(1))
	logon := byte(r.number(1))
	index := int(r.number(1))
	if r.bad || index >= len(b.indices)/4 {
		return nil, mapiBadROP
	}
	if op == ropLogon {
		return b.logon(ctx, r, logon, index, now), 0
	}
	if op == ropSaveChangesMessage {
		return b.deferDraftSave(ctx, r, logon, index), 0
	}
	if op == ropSaveChangesAttachment {
		return b.saveDraftAttachment(r, logon, index), 0
	}
	handle := binary.LittleEndian.Uint32(b.indices[index*4:])
	object := b.handles[handle]
	accessible := object.kind != 0 && object.logon == logon
	if !accessible {
		object = mapiObject{}
	}
	if trace := traceRequestFromContext(ctx); trace != nil && trace.diagnostics != nil && object.folder != 0 && op != ropOpenFolder {
		trace.setMAPIRole(b.propertyObjectRole(mapiObject{kind: mapiFolderObject, folder: object.folder}), object.folder)
	}
	switch op {
	case ropRelease:
		if accessible {
			delete(b.handles, handle)
			if object.kind == mapiStreamObject {
				b.releaseFAIStream(object)
			} else if object.kind == mapiLogonObject {
				b.releaseLogon(logon)
			} else if object.kind == mapiDraftObject || object.kind == mapiOutAttachmentObject || object.kind == mapiAssociatedObject {
				for id, child := range b.handles {
					if child.stream != nil && child.stream.parent == handle || child.attachmentParent == handle || child.destination != nil && child.destination.parent == handle {
						delete(b.handles, id)
					}
				}
			}
			binary.LittleEndian.PutUint32(b.indices[index*4:], mapiUnusedHandle)
		}
		return nil, 0
	case ropOpenFolder:
		return b.openFolder(ctx, r, object), 0
	case ropCreateFolder:
		return b.createFolder(ctx, r, object), 0
	case ropGetTransportFolder:
		if object.kind != mapiLogonObject {
			return mapiROPResult(op, index, mapiInvalidObject), 0
		}
		// The per-mailbox Outbox supports both SaveChanges and SubmitMessage.
		return binary.LittleEndian.AppendUint64(mapiROPResult(op, index, 0), b.tree.special[5]), 0
	case ropCreateMessage:
		return b.createDraft(ctx, r, object, now), 0
	case ropReloadCached:
		if r.number(2) != 0 || r.bad {
			return mapiROPResult(op, index, mapiBadROP), 0
		}
		if object.kind == mapiAssociatedObject {
			return object.associated.appendMessageInfo(mapiROPResult(op, index, 0)), 0
		}
		if object.kind == mapiPIMObject {
			// Empty subject prefix and normalised subject on a fresh import,
			// with an empty recipient table.
			return append(mapiROPResult(op, index, 0), 0, 1, 1, 0, 0, 0, 0, 0), 0
		}
		if object.kind == 0 {
			return mapiROPResult(op, index, mapiInvalidObject), 0
		}
		return mapiROPResult(op, index, mapiNotSupported), 0
	case ropSetProperties:
		if object.kind == mapiAssociatedObject {
			return b.setAssociated(r, handle, index, object), 0
		}
		if object.kind == mapiFolderObject || object.kind == mapiLogonObject {
			return b.setFolderProperties(ctx, r, index, object), 0
		}
		if object.kind == 0 {
			r.take(int(r.number(2)))
			return mapiROPResult(op, index, mapiInvalidObject), 0
		}
		if object.kind == mapiOutAttachmentObject {
			return b.setOutAttachmentProperties(r, handle, index, object), 0
		}
		if object.kind == mapiPIMObject {
			return b.setPIMProperties(ctx, r, handle, index, object), 0
		}
		return b.setDraftProperties(r, handle, index, object), 0
	case ropRemoveRecipients, ropModifyRecipients:
		return b.modifyDraftRecipients(ctx, r, op, handle, index, object), 0
	case ropReadRecipients:
		return b.readDraftRecipients(r, index, object, budget)
	case ropSubmitMessage, ropTransportSend:
		return b.deferDraftSubmit(ctx, r, op, handle, index, object), 0
	case ropGetAddressTypes:
		if object.kind != mapiLogonObject {
			return mapiROPResult(op, index, mapiInvalidObject), 0
		}
		const addressTypes = "SMTP\x00EX\x00"
		out := binary.LittleEndian.AppendUint16(mapiROPResult(op, index, 0), 2)
		out = binary.LittleEndian.AppendUint16(out, uint16(len(addressTypes)))
		return append(out, addressTypes...), 0
	case ropGetPermissionsTable:
		return b.openPermissions(ctx, r, object), 0
	case ropGetRulesTable:
		return b.openRules(r, object), 0
	case ropModifyRules:
		return b.modifyRules(ctx, r, index, object), 0
	case ropRegisterNotification:
		return b.registerNotification(ctx, r, object), 0
	case ropGetLocalReplicaIDs:
		return b.getLocalReplicaIDs(r, index, object), 0
	case ropSyncConfigure:
		return b.configureSync(r, object), 0
	case ropSyncStateBegin, ropSyncStateContinue, ropSyncStateEnd:
		return b.uploadSyncState(r, op, handle, index, object), 0
	case ropSyncOpenCollector:
		return b.syncOpenCollector(ctx, r, object), 0
	case ropSyncImportMessage:
		return b.syncImportMessage(ctx, r, handle, object, now), 0
	case ropSyncImportHierarchy:
		return b.syncImportHierarchy(ctx, r, index, handle, object), 0
	case ropSyncImportMove:
		return b.syncImportMove(r, index, handle, object), 0
	case ropSyncImportDeletes:
		return b.syncImportDeletes(r, index, object), 0
	case ropSyncImportRead:
		return b.syncImportReadStates(r, index, object), 0
	case ropSyncGetTransferState:
		return b.syncTransferState(r, object), 0
	case ropFastTransferCopyTo, ropFastTransferCopyProperties:
		return b.fastTransferCopyTo(ctx, r, op, object), 0
	case ropFastTransferGetBuffer:
		return b.getSyncBuffer(ctx, r, handle, index, object, budget)
	case ropGetHierarchyTable, ropGetContentsTable:
		return b.openTable(ctx, r, op, object), 0
	case ropSetColumns:
		_ = r.number(1) // Execute completes this operation synchronously.
		tags := mapiReadTags(r, int(r.number(2)))
		if !object.kind.isTable() {
			return mapiROPResult(op, index, mapiInvalidObject), 0
		}
		object.columns = tags
		b.handles[handle] = object
		return append(mapiROPResult(op, index, 0), 0), 0 // TBLSTAT_COMPLETE
	case ropRestrict:
		return b.restrictTable(ctx, r, handle, index, object), 0
	case ropSortTable:
		return b.sortTable(ctx, r, handle, index, object), 0
	case ropExpandRow, ropCollapseRow:
		return b.changeCategory(ctx, r, op, handle, index, object, budget)
	case ropGetCollapseState, ropSetCollapseState, ropSeekRowBookmark, ropCreateBookmark, ropFreeBookmark:
		return b.categoryBookmark(ctx, r, op, handle, index, object, budget)
	case ropResetTable:
		if !object.kind.isTable() {
			return mapiROPResult(op, index, mapiInvalidObject), 0
		}
		if !b.folderAllowed(ctx, b.tree.folders[object.folder]) {
			return mapiROPResult(op, index, mapiAccessDenied), 0
		}
		object.restriction = nil
		object.columns, object.sort, object.categories, object.position = nil, nil, nil, 0
		b.handles[handle] = object
		return mapiROPResult(op, index, 0), 0
	case ropFindRow:
		return b.findRow(ctx, r, handle, index, object, budget)
	case ropQueryRows:
		return b.queryRows(ctx, r, handle, index, object, budget)
	case ropQueryColumnsAll:
		return b.queryColumnsAll(ctx, index, object, budget)
	case ropGetStatus, ropAbort:
		return b.tableStatus(ctx, op, index, object), 0
	case ropQueryPosition, ropSeekRow, ropSeekRowFractional:
		return b.tablePosition(ctx, r, op, handle, index, object), 0
	case ropGetStoreState:
		if object.kind != mapiLogonObject {
			return mapiROPResult(op, index, mapiInvalidObject), 0
		}
		// Tayga does not expose Exchange mailbox maintenance state flags.
		return binary.LittleEndian.AppendUint32(mapiROPResult(op, index, 0), 0), 0
	case ropIDFromLongTermID:
		return b.idFromLongTermID(r, index, object), 0
	case ropSetReplicaMidsetDeleted:
		return b.discardReplicaIDs(ctx, r, index, object), 0
	case ropLongTermID:
		id := r.number(8)
		if object.kind != mapiLogonObject {
			return mapiROPResult(op, index, mapiInvalidObject), 0
		}
		if folder, ok := b.tree.folders[id]; ok {
			if !b.folderAllowed(ctx, folder) {
				return mapiROPResult(op, index, mapiNotFound), 0
			}
		} else if ref, ok := b.messages[id]; !ok || !b.folderAllowed(ctx, b.tree.folders[ref.folder]) {
			return mapiROPResult(op, index, mapiNotFound), 0
		}
		out := mapiGUID(mapiROPResult(op, index, 0), mapiStoreGUID(b.user, "replica"))
		wire := binary.LittleEndian.AppendUint64(nil, id)
		return append(append(out, wire[2:]...), 0, 0), 0
	case ropOpenMessage:
		return b.openMessage(ctx, r, object, budget), 0
	case ropGetAttachmentTable, ropOpenAttachment:
		if object.kind == mapiDraftObject {
			return b.openDraftAttachment(r, op, handle, object), 0
		}
		return b.openAttachment(ctx, r, op, object), 0
	case ropCreateAttachment:
		return b.createDraftAttachment(r, handle, object), 0
	case ropDeleteAttachment:
		return b.removeDraftAttachment(r, handle, index, object), 0
	case ropOpenStream:
		return b.openStream(ctx, r, handle, object), 0
	case ropReadStream:
		return b.readStream(ctx, r, handle, index, object, budget)
	case ropGetStreamSize, ropSeekStream:
		return b.streamPosition(ctx, r, op, handle, index, object), 0
	case ropWriteStream, ropSetStreamSize, ropCommitStream, ropWriteAndCommitStream:
		return b.editDraftStream(r, op, handle, index, object), 0
	case ropGetPropertiesAll, ropGetPropertiesList:
		return b.enumerateProperties(ctx, r, op, index, object, budget)
	case ropDeleteProperties:
		return b.deleteAssociatedProperties(ctx, r, handle, index, object), 0
	case ropGetProperties:
		size := int(r.number(2))
		wantUnicode := uint16(r.number(2))
		tags := mapiReadTags(r, int(r.number(2)))
		return b.getProperties(ctx, index, object, tags, size, wantUnicode), 0
	case ropQueryNamedProperties:
		return b.queryNamedProperties(ctx, r, index, object, budget)
	case ropIDsFromNames:
		return b.idsFromNames(ctx, r, index, accessible), 0
	case ropNamesFromIDs:
		return b.namesFromIDs(ctx, r, index, accessible), 0
	default:
		return (&mapiCall{mapiROPBatch: b, ctx: ctx, r: r, op: op, index: index, handle: handle, object: object, budget: budget, now: now, logonID: logon}).dispatch()
	}
}

func mapiROPResult(op byte, index int, status uint32) []byte {
	return binary.LittleEndian.AppendUint32([]byte{op, byte(index)}, status)
}

func mapiReadTags(r *mapiReader, count int) []uint32 {
	if count > mapiMaxColumns || count > len(r.data)/4 {
		r.bad = true
		return nil
	}
	tags := make([]uint32, count)
	for i := range tags {
		tags[i] = uint32(r.number(4))
	}
	return tags
}

func (b *mapiROPBatch) addHandle(index int, object mapiObject) uint32 {
	if index >= len(b.indices)/4 {
		return mapiBadROP
	}
	if len(b.handles) >= mapiMaxHandles || b.nextHandle >= mapiUnusedHandle-1 {
		return mapiCallFailed
	}
	if b.handles == nil {
		b.handles = make(map[uint32]mapiObject)
	}
	b.nextHandle++
	b.handles[b.nextHandle] = object
	binary.LittleEndian.PutUint32(b.indices[index*4:], b.nextHandle)
	return 0
}

func (b *mapiROPBatch) releaseLogon(logon byte) {
	for handle, object := range b.handles {
		if object.logon == logon {
			delete(b.handles, handle)
		}
	}
}

func mapiStoreGUID(user *storage.User, role string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("tayga:mapi:"+role+":"+user.TenantID+":"+user.ID))
}

// FIDs and MIDs share replica 1. The six remaining bytes identify the object
// independently of the connection and the ordering of an IMAP mailbox list.
func mapiObjectID(user *storage.User, kind, id string) uint64 {
	digest := sha256.Sum256([]byte(user.TenantID + "\x00" + user.ID + "\x00" + kind + "\x00" + id))
	return binary.LittleEndian.Uint64(digest[:])&0xffffffffffff0000 | 1
}

func (b *mapiROPBatch) logon(ctx context.Context, r *mapiReader, logon byte, index int, now time.Time) []byte {
	flags := byte(r.number(1))
	_ = r.take(8) // OpenFlags and unused StoreState.
	dn := r.take(int(r.number(2)))
	if r.bad {
		return nil
	}
	if flags&1 == 0 {
		return mapiROPResult(ropLogon, index, mapiNotSupported)
	}
	if len(dn) != 0 && (dn[len(dn)-1] != 0 || !mapiOwnDN(b.user, string(dn[:len(dn)-1]))) {
		return mapiROPResult(ropLogon, index, mapiAccessDenied)
	}
	tree, err := loadMAPIFolders(ctx, b.store, b.user)
	if err != nil {
		return mapiROPResult(ropLogon, index, mapiCallFailed)
	}
	b.tree = tree
	b.releaseLogon(logon)
	if status := b.addHandle(index, mapiObject{kind: mapiLogonObject, logon: logon, trashImports: make(map[uint64]uint64)}); status != 0 {
		return mapiROPResult(ropLogon, index, status)
	}
	out := append(mapiROPResult(ropLogon, index, 0), flags&7)
	for _, id := range b.tree.special {
		out = binary.LittleEndian.AppendUint64(out, id)
	}
	out = mapiGUID(append(out, 3), mapiStoreGUID(b.user, "mailbox"))
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = mapiGUID(out, mapiStoreGUID(b.user, "replica"))
	t := now.UTC()
	out = append(out, byte(t.Second()), byte(t.Minute()), byte(t.Hour()), byte(t.Weekday()), byte(t.Day()), byte(t.Month()))
	out = binary.LittleEndian.AppendUint16(out, uint16(t.Year()))
	out = binary.LittleEndian.AppendUint64(out, 0) // Stable GWART version.
	return binary.LittleEndian.AppendUint32(out, 0)
}

func loadMAPIFolders(ctx context.Context, store storage.Driver, user *storage.User) (*mapiFolderTree, error) {
	mailboxes, err := store.ListMailboxes(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	var imported map[string]uint64
	if reader, ok := store.(mapiReplicaReader); ok {
		imported, err = reader.MAPIReplicaActive(ctx, user.ID, "folder")
		if err != nil {
			return nil, err
		}
	}
	tree := &mapiFolderTree{folders: make(map[uint64]mapiFolder, 13+len(mailboxes))}
	tree.drafts = mapiObjectID(user, "special", "Drafts")
	roles := map[string]int{"inbox": 4, "sent": 6, "trash": 7}
	names := make(map[string]uint64, len(mailboxes))
	for _, mb := range mailboxes {
		if mb.UserID != user.ID {
			continue
		}
		id := mapiObjectID(user, "folder", mb.ID)
		if key := imported[mb.ID]; key != 0 {
			id = mapiReplicaID(key)
		}
		role := storage.SystemMailboxRole(mb.Name)
		if role == "drafts" {
			id = tree.drafts
		} else if role == "sent" {
			id = mapiObjectID(user, "special", "Sent Items")
		} else if role == "trash" {
			id = mapiObjectID(user, "special", "Deleted Items")
		} else if strings.EqualFold(mb.Name, "Outbox") {
			id = mapiObjectID(user, "special", "Outbox")
			tree.special[5] = id
		}
		if special, ok := roles[role]; ok {
			tree.special[special] = id
		}
		names[mb.Name] = id
	}
	reserved := [...]string{
		"Mailbox", "Deferred Action", "Spooler Queue", "Top of Information Store",
		"Inbox", "Outbox", "Sent Items", "Deleted Items", "Common Views", "Schedule",
		"Search", "Views", "Shortcuts",
	}
	for i, name := range reserved {
		if tree.special[i] == 0 {
			tree.special[i] = mapiObjectID(user, "special", name)
			parent := tree.special[0]
			if i == 0 {
				parent = 0
			} else if i >= 4 && i <= 7 {
				parent = tree.special[3]
			}
			tree.folders[tree.special[i]] = mapiFolder{fid: tree.special[i], parent: parent, name: name}
		}
	}
	for _, mb := range mailboxes {
		id, ok := names[mb.Name]
		if !ok || mb.UserID != user.ID {
			continue
		}
		parent := tree.special[3]
		name := mb.Name
		if prefix, leaf, found := strings.Cut(name, "/"); found {
			if last := strings.LastIndex(name, "/"); last > len(prefix) {
				prefix, leaf = name[:last], name[last+1:]
			}
			if fid, exists := names[prefix]; exists {
				parent, name = fid, leaf
			}
		}
		tree.folders[id] = mapiFolder{fid: id, parent: parent, name: name, mailbox: mb.ID}
	}
	if _, ok := tree.folders[tree.drafts]; !ok {
		tree.folders[tree.drafts] = mapiFolder{fid: tree.drafts, parent: tree.special[3], name: "Drafts"}
	}
	if err := tree.addCollections(ctx, store, user); err != nil {
		return nil, err
	}
	if online, ok := store.(mapiOnlineFolderStore); ok {
		private, err := online.ListMAPIPrivateFolders(ctx, user.ID)
		if err != nil {
			return nil, err
		}
		for _, folder := range private {
			if _, found := tree.folders[folder.ID]; !found {
				tree.folders[folder.ID] = mapiFolder{fid: folder.ID, parent: folder.Parent, name: folder.Name, folderType: folder.Type}
			}
		}
	}
	tree.sortFolders()
	return tree, nil
}

func (tree *mapiFolderTree) sortFolders() {
	tree.order = slices.Collect(maps.Keys(tree.folders))
	slices.SortFunc(tree.order, func(left, right uint64) int {
		order := strings.Compare(tree.folders[left].name, tree.folders[right].name)
		if order == 0 {
			if left < right {
				return -1
			}
			if left > right {
				return 1
			}
		}
		return order
	})
}

func (b *mapiROPBatch) openFolder(ctx context.Context, r *mapiReader, object mapiObject) (response []byte) {
	output, fid, flags := int(r.number(1)), r.number(8), r.number(1)
	if trace := traceRequestFromContext(ctx); trace != nil {
		defer func() {
			if !r.bad && len(response) >= 6 {
				role := b.propertyObjectRole(mapiObject{kind: mapiFolderObject, folder: fid})
				if trace.diagnostics != nil {
					trace.setMAPIRole(role, fid)
				}
				if len(trace.MAPIFolderOpens) >= mapiMaxLoggedReads {
					return
				}
				trace.MAPIFolderOpens = append(trace.MAPIFolderOpens, fmt.Sprintf("%s:0x%08x", role, binary.LittleEndian.Uint32(response[2:6])))
			}
		}()
	}
	switch {
	case object.kind != mapiLogonObject && object.kind != mapiFolderObject:
		return mapiROPResult(ropOpenFolder, output, mapiInvalidObject)
	case flags&^uint64(4) != 0:
		return mapiROPResult(ropOpenFolder, output, mapiNotSupported)
	}
	if folder, found := b.tree.folders[fid]; !found || !b.folderAllowed(ctx, folder) {
		return mapiROPResult(ropOpenFolder, output, mapiNotFound)
	}
	if status := b.addHandle(output, mapiObject{kind: mapiFolderObject, logon: object.logon, folder: fid}); status != 0 {
		return mapiROPResult(ropOpenFolder, output, status)
	}
	return append(mapiROPResult(ropOpenFolder, output, 0), 0, 0)
}
