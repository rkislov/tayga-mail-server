// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"math"
	"net/mail"
	"slices"
	"sort"

	"github.com/google/uuid"
)

const (
	fxChange        = 0x40120003
	fxDelete        = 0x40130003
	fxEnd           = 0x40140003
	fxMessage       = 0x40150003
	fxRead          = 0x402f0003
	fxStateBegin    = 0x403a0003
	fxStateEnd      = 0x403b0003
	fxDeleteProp    = 0x40160003
	fxNewAttach     = 0x40000003
	fxEndAttach     = 0x400e0003
	fxStartRecip    = 0x40030003
	fxEndRecip      = 0x40040003
	fxTagDeleted    = 0x67e50102
	fxTagOutOfScope = 0x40210102
	fxTagRead       = 0x402d0102
	fxTagUnread     = 0x402e0102
	fxSourceKey     = 0x65e00102
	fxParentSource  = 0x65e10102
	fxChangeKey     = 0x65e20102
	fxPredecessor   = 0x65e30102
	fxModified      = 0x30080040
	fxAssociated    = 0x67aa000b
	fxRecipients    = 0x0e12000d
	fxAttachments   = 0x0e13000d
)

type mapiFastAtom struct {
	end      int
	variable bool
}

// Shared objects can leave a folder or become private while the receiver
// fetches a multi-part copy. Keep only the identity for each byte interval.
type mapiSharedRange struct {
	start, end   int
	id, revision string
}

type mapiFastFragment struct {
	useCPID bool
	shared  []mapiSharedRange
	names   map[uint16][]byte
	data    []byte
	atoms   []mapiFastAtom
}

func (f *mapiFastFragment) add(value []byte, variable bool) {
	if len(value) != 0 {
		f.data = append(f.data, value...)
		f.atoms = append(f.atoms, mapiFastAtom{end: len(f.data), variable: variable})
	}
}

func (f *mapiFastFragment) marker(tag uint32) {
	f.add(mapiWords(tag), false)
}

func (f *mapiFastFragment) property(tag uint32, value []byte) {
	if value == nil {
		return
	}
	// MS-OXCFXICS 2.2.4.1.1.1 and 3.2.5.10. Only change the type
	// on the wire. The local type still determines the value framing.
	wireTag := tag
	if f.useCPID {
		switch uint16(tag) {
		case 0x001f:
			wireTag = tag&0xffff0000 | (0x8000 + 1200)
		case 0x001e:
			wireTag = tag&0xffff0000 | (0x8000 + 1252)
		}
	}
	definition := mapiWords(wireTag)
	if id := uint16(tag >> 16); id >= 0x8000 {
		set := mapiNamedSet(id)
		if name := f.names[id]; len(name) >= 18 {
			// FastTransfer emits GUID, kind and unprefixed LID or UTF-16 name.
			definition = append(definition, name[1:17]...)
			definition = append(definition, name[0])
			if name[0] == 0 {
				definition = append(definition, name[17:]...)
			} else {
				definition = append(definition, name[18:]...)
			}
		} else if set != uuid.Nil {
			definition = binary.LittleEndian.AppendUint32(append(mapiGUID(definition, set), 0), uint32(id))
		} else {
			return
		}
	}
	f.add(definition, false)
	if kind := uint16(tag); kind&0x1000 != 0 {
		r := mapiReader{data: value}
		n := r.number(4)
		if n > 4096 || r.bad {
			return
		}
		f.add(mapiWords(uint32(n)), false)
		for range n {
			start := r.data
			mapiReadDraftValue(&r, kind&^0x1000, 1252)
			if r.bad {
				return
			}
			data := start[:len(start)-len(r.data)]
			if kind == 0x1102 {
				data = data[2:]
			}
			if kind == 0x101e || kind == 0x101f || kind == 0x1102 {
				f.add(mapiWords(uint32(len(data))), false)
				f.add(data, true)
			} else {
				f.add(data, false)
			}
		}
		return
	}
	switch uint16(tag) {
	case 0x000b:
		f.add([]byte{value[0], 0}, false)
	case 0x001e, 0x001f, 0x0102, 0x00fb:
		f.add(mapiWords(uint32(len(value))), false)
		f.add(value, true)
	default:
		if tag == mapiSyncGiven {
			f.add(mapiWords(uint32(len(value))), false)
			f.add(value, true)
		} else {
			f.add(value, false)
		}
	}
}

// A response can end inside a variable-length value, but never inside a
// property definition, length, marker, or fixed-size value.
func (f mapiFastFragment) split(start, limit int) int {
	target := min(len(f.data), start+limit)
	i := sort.Search(len(f.atoms), func(i int) bool { return f.atoms[i].end >= target })
	if i == len(f.atoms) || f.atoms[i].end == target || f.atoms[i].variable {
		return target
	}
	if i == 0 {
		return start
	}
	return max(start, f.atoms[i-1].end)
}

func (b *mapiROPBatch) syncFinalFragment(s *mapiSyncContext) mapiFastFragment {
	var f mapiFastFragment
	replicaID := []byte{1, 0}
	if len(s.snapshot.deleted) != 0 || len(s.snapshot.outOfScope) != 0 {
		f.marker(fxDelete)
		f.property(fxTagDeleted, mapiEncodeIDSet(replicaID, s.snapshot.deleted))
		f.property(fxTagOutOfScope, mapiEncodeIDSet(replicaID, s.snapshot.outOfScope))
	}
	if len(s.snapshot.read) != 0 || len(s.snapshot.unread) != 0 {
		f.marker(fxRead)
		f.property(fxTagRead, mapiEncodeIDSet(replicaID, s.snapshot.read))
		f.property(fxTagUnread, mapiEncodeIDSet(replicaID, s.snapshot.unread))
	}
	f.marker(fxStateBegin)
	replica := b.syncReplica()
	for _, tag := range []uint32{mapiSyncGiven, mapiSyncSeen, mapiSyncSeenFAI, mapiSyncSeenRead} {
		if s.kind == mapiSyncHierarchy && (tag == mapiSyncSeenFAI || tag == mapiSyncSeenRead) {
			continue
		}
		f.property(tag, mapiEncodeIDSet(replica, s.snapshot.state[tag]))
	}
	f.marker(fxStateEnd)
	if !s.stateOnly {
		f.marker(fxEnd)
	}
	return f
}

func (b *mapiROPBatch) syncChangeFragment(ctx context.Context, s *mapiSyncContext, item mapiSyncItem) (mapiFastFragment, uint32) {
	f := mapiFastFragment{useCPID: s.send&2 != 0}
	replica := b.syncReplica()
	source := mapiXID(replica, mapiGlobalCounter(item.objectID))
	change := mapiCurrentChange(replica, item.change, item.changeKey)
	pcl, valid := mapiReadPCL(item.lineage)
	if !valid || !pcl.include(change) {
		return f, mapiCallFailed
	}
	predecessors := pcl.marshal()
	textKind := uint32(0x001f)
	if s.flags&mapiSyncUnicode == 0 && s.send&0x0a == 0 {
		textKind = 0x001e
	}
	f.marker(fxChange)
	if s.kind == mapiSyncHierarchy {
		folder := item.folder
		f.property(fxParentSource, mapiXID(replica, mapiGlobalCounter(folder.parent)))
		f.property(fxSourceKey, source)
		f.property(fxModified, mapiFileTime(item.modified))
		f.property(fxChangeKey, change)
		f.property(fxPredecessor, predecessors)
		f.property(0x30010000|textKind, mapiTextProperty(uint16(textKind), folder.name))
		if s.extra&mapiSyncEID != 0 {
			f.property(0x67480014, binary.LittleEndian.AppendUint64(nil, folder.fid))
		}
		if s.extra&mapiSyncEID != 0 || s.flags&mapiSyncNoForeign != 0 {
			f.property(0x67490014, binary.LittleEndian.AppendUint64(nil, folder.parent))
		}
		if !slices.Contains(s.tags, 0x36130000|textKind) {
			f.property(0x36130000|textKind, mapiTextProperty(uint16(textKind), b.folderContainerClass(ctx, folder)))
		}
		for _, tag := range []uint32{mapiAppointmentEntryID, mapiContactEntryID, mapiJournalEntryID, mapiNoteEntryID, mapiTaskEntryID, mapiDraftsEntryID} {
			if s.flags&mapiSyncOnly != 0 || !slices.Contains(s.tags, tag) {
				f.property(tag, b.specialFolderEntryID(folder, tag))
			}
		}
		if !folder.shared {
			for _, tag := range []uint32{0x30040000 | textKind, 0x10f4000b, 0x3fe4000b, 0x3fe5000b, mapiNetFolderFlags} {
				if s.includes(tag) {
					f.property(tag, b.folderProperty(ctx, folder, tag))
				}
			}
		}
		if !slices.Contains(s.tags, 0x360a000b) {
			var hasChild byte
			if item.childFolders {
				hasChild = 1
			}
			f.property(0x360a000b, []byte{hasChild})
		}
		return f, 0
	}

	f.property(fxSourceKey, source)
	modified := mapiFileTime(item.modified)
	if modified == nil {
		modified = make([]byte, 8)
	}
	f.property(fxModified, modified)
	f.property(fxChangeKey, change)
	f.property(fxPredecessor, predecessors)
	if item.associated != nil && !item.normalMetadata {
		f.property(fxAssociated, []byte{1})
	} else {
		f.property(fxAssociated, []byte{0})
	}
	if s.extra&mapiSyncEID != 0 {
		f.property(0x674a0014, binary.LittleEndian.AppendUint64(nil, item.objectID))
	}
	if s.extra&mapiSyncSize != 0 {
		var size int64
		if item.message != nil {
			size = item.message.Size
		}
		f.property(0x0e080003, mapiWords(uint32(min(max(size, 0), math.MaxUint32))))
	}
	if s.extra&mapiSyncCN != 0 {
		f.property(0x67a40014, binary.LittleEndian.AppendUint64(nil, mapiReplicaID(item.change)))
	}
	f.marker(fxMessage)
	if item.associated != nil {
		filter := s
		if !item.normalMetadata && s.flags&mapiSyncOnly != 0 && s.flags&mapiSyncIgnoreOnFAI != 0 {
			filter = &mapiSyncContext{}
		}
		if !b.transferProperties(ctx, &f, filter, item.associated, s.send|byte(s.flags&mapiSyncUnicode), !item.normalMetadata && b.tree != nil && item.folder.fid == b.tree.special[4]) {
			return mapiFastFragment{}, mapiCallFailed
		}
		f.emptyChildren(filter)
	} else if item.pim != nil {
		b.syncPIMProperties(&f, s, item, textKind)
		f.emptyChildren(s)
	} else if !b.syncMailProperties(&f, s, item, textKind) {
		return mapiFastFragment{}, mapiCallFailed
	}
	if len(f.data) > maxMAPIFastFragment {
		return mapiFastFragment{}, mapiOutOfMemory
	}
	return f, 0
}

// Associated items store RPC values. FastTransfer uses its own length prefix.
func (f *mapiFastFragment) associatedProperty(tag uint32, v []byte) bool {
	switch uint16(tag) {
	case 0x0102, 0x00fb:
		if len(v) < 2 || int(binary.LittleEndian.Uint16(v)) != len(v)-2 {
			return false
		}
		v = v[2:]
	case 0x000b:
		if len(v) != 1 {
			return false
		}
	}
	f.property(tag, v)
	return true
}

func mapiXID(replica []byte, counter uint64) []byte {
	return append(append(make([]byte, 0, 22), replica...), binary.BigEndian.AppendUint64(nil, counter)[2:]...)
}

func (s *mapiSyncContext) includes(tag uint32) bool {
	kind := uint16(tag) &^ 0x1000
	listed := slices.Contains(s.tags, tag) || slices.Contains(s.tags, tag&0xffff0000) ||
		(kind == 0x001e || kind == 0x001f) && slices.Contains(s.tags, tag^1)
	return listed == (s.flags&mapiSyncOnly != 0)
}

func (b *mapiROPBatch) syncPIMProperties(f *mapiFastFragment, s *mapiSyncContext, item mapiSyncItem, textKind uint32) {
	tags := []uint32{0x001a0000 | textKind, 0x00370000 | textKind, 0x30010000 | textKind,
		0x0e070003, 0x30070040, 0x10000000 | textKind, 0x10130102}
	switch item.folder.kind {
	case kindCalendar:
		tags = append(tags, 0x00600040, 0x00610040, 0x82050003, 0x82080000|textKind, 0x820d0040, 0x820e0040, 0x8215000b)
	case kindContacts:
		for _, id := range []uint32{0x3a06, 0x3a08, 0x3a09, 0x3a11, 0x3a16, 0x3a17, 0x3a1c, 0x3a44, 0x8005, 0x8080, 0x8082, 0x8083, 0x8093} {
			tags = append(tags, id<<16|textKind)
		}
	case kindNotes:
		tags = append(tags, 0x8b000003)
	case kindTasks:
		tags = append(tags, mapiTaskPropertyTags[:]...)
	}
	for _, tag := range tags {
		if !s.includes(tag) {
			continue
		}
		switch tag >> 16 {
		case 0x1000:
			f.property(tag, mapiFXText(textKind, item.pim.text))
		case 0x1013:
			if item.pim.html != "" {
				f.property(tag, []byte(item.pim.html))
			}
		default:
			f.property(tag, b.pimProperty(item.folder, item.pim, tag))
		}
	}
}

func (b *mapiROPBatch) syncMailProperties(f *mapiFastFragment, s *mapiSyncContext, item mapiSyncItem, textKind uint32) bool {
	msg := item.message
	object := mapiObject{kind: mapiMessageObject, folder: item.folder.fid, message: msg}
	tags := []uint32{0x001a0000 | textKind, 0x00370000 | textKind, 0x0e1d0000 | textKind,
		0x0c1a0000 | textKind, 0x0c1f0000 | textKind, 0x5d010000 | textKind, 0x0e040000 | textKind,
		0x10350000 | textKind, 0x0e060040, 0x00390040, 0x0e070003}
	for _, tag := range tags {
		if s.includes(tag) {
			f.property(tag, b.messageProperty(object, tag))
		}
	}

	bodyTag := 0x10000000 | textKind
	if !s.includes(bodyTag) && !s.includes(0x10130102) && !s.includes(fxRecipients) &&
		!s.includes(fxAttachments) && !s.includes(0x0e1b000b) {
		return true
	}
	content := b.readMAPIBody(msg, 16<<20)
	if content == nil {
		return false
	}
	if s.includes(bodyTag) {
		f.property(bodyTag, mapiFXText(textKind, content.Text))
	}
	if s.includes(0x10130102) && content.HTML != "" {
		f.property(0x10130102, []byte(content.HTML))
	}
	if s.includes(0x0e1b000b) {
		var hasAttachments byte
		if len(content.Attachments) != 0 {
			hasAttachments = 1
		}
		f.property(0x0e1b000b, []byte{hasAttachments})
	}
	if s.includes(fxRecipients) {
		f.marker(fxDeleteProp)
		f.add(mapiWords(fxRecipients), false)
		syncRecipients(f, content, textKind)
	}
	if s.includes(fxAttachments) {
		f.marker(fxDeleteProp)
		f.add(mapiWords(fxAttachments), false)
		for index, attachment := range content.Attachments {
			f.marker(fxNewAttach)
			f.property(0x0e210003, mapiWords(uint32(index)))
			for _, tag := range []uint32{0x37050003, 0x37140003, 0x37040000 | textKind, 0x37070000 | textKind,
				0x370e0000 | textKind, 0x37120000 | textKind, 0x37130000 | textKind} {
				f.property(tag, mapiFileProperty(&attachment, index, tag))
			}
			f.property(0x37010102, attachment.Data)
			f.marker(fxEndAttach)
		}
	}
	return true
}

func syncRecipients(f *mapiFastFragment, content *messageContent, textKind uint32) {
	var row uint32
	for i, value := range []string{content.To, content.Cc} {
		addresses, err := mail.ParseAddressList(value)
		if err != nil {
			continue
		}
		for _, address := range addresses {
			name := address.Name
			if name == "" {
				name = address.Address
			}
			f.marker(fxStartRecip)
			f.property(0x30000003, mapiWords(row))
			f.property(0x0c150003, mapiWords(uint32(i+1)))
			f.property(0x30010000|textKind, mapiTextProperty(uint16(textKind), name))
			f.property(0x30020000|textKind, mapiTextProperty(uint16(textKind), "SMTP"))
			f.property(0x30030000|textKind, mapiTextProperty(uint16(textKind), address.Address))
			f.property(0x39fe0000|textKind, mapiTextProperty(uint16(textKind), address.Address))
			f.marker(fxEndRecip)
			row++
		}
	}
}

func mapiFXText(kind uint32, value string) []byte {
	if kind == 0x001e {
		return mapiASCII(nil, value)
	}
	return mapiUnicode(nil, value)
}
