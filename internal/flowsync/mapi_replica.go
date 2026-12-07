// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
)

const ropGetLocalReplicaIDs = 0x7f

type mapiReplicaReader interface {
	MAPIReplicaActive(context.Context, string, string) (map[string]uint64, error)
}

type mapiReplicaStore interface {
	mapiReplicaReader
	ReserveMAPIReplicaIDs(context.Context, string, uint32) (uint64, error)
	MAPIReplicaKeyAllocated(context.Context, string, uint64) (bool, error)
	MAPIReplicaObject(context.Context, string, uint64) (storage.MAPIReplicaObject, error)
}

func (b *mapiROPBatch) getLocalReplicaIDs(r *mapiReader, index int, object mapiObject) []byte {
	count := uint32(r.number(4))
	out := append(mapiROPResult(ropGetLocalReplicaIDs, index, 0), make([]byte, 22)...)
	if object.kind != mapiLogonObject {
		return mapiROPResult(ropGetLocalReplicaIDs, index, mapiInvalidObject)
	}
	store, ok := b.store.(mapiReplicaStore)
	if !ok {
		return mapiROPResult(ropGetLocalReplicaIDs, index, mapiNotSupported)
	}
	if count == 0 {
		return mapiROPResult(ropGetLocalReplicaIDs, index, mapiBadROP)
	}
	b.effects = append(b.effects, mapiWriteEffect{answer: out, apply: func(ctx context.Context) uint32 {
		first, err := store.ReserveMAPIReplicaIDs(ctx, b.user.ID, count)
		if err != nil {
			return mapiCallFailed
		}
		copy(out[6:], mapiXID(b.syncReplica(), first))
		return 0
	}})
	// Reserve the exact reply bytes before queuing the storage write.
	return out
}

func (b *mapiROPBatch) messageID(id string) uint64 {
	if key := b.cachedMessages[id]; key != 0 {
		return mapiReplicaID(key)
	}
	return mapiObjectID(b.user, "message", id)
}

func (b *mapiROPBatch) loadReplicaMessages(ctx context.Context) error {
	reader, ok := b.store.(mapiReplicaReader)
	if !ok {
		return nil
	}
	messages, err := reader.MAPIReplicaActive(ctx, b.user.ID, "message")
	b.cachedMessages = messages
	return err
}

func (b *mapiROPBatch) nativeReplicaID(kind string, key uint64) string {
	tag := binary.BigEndian.AppendUint64([]byte(kind+"\x00"), key)
	return uuid.NewSHA1(mapiStoreGUID(b.user, "offline-object"), tag).String()
}

func (b *mapiROPBatch) newReplicaKey(ctx context.Context, source []byte) (uint64, uint32) {
	if len(source) != 22 || !bytes.Equal(source[:16], b.syncReplica()) {
		return 0, mapiNotSupported
	}
	store, ok := b.store.(mapiReplicaStore)
	if !ok {
		return 0, mapiNotSupported
	}
	key := mapiWireCounter(source[16:])
	allocated, err := store.MAPIReplicaKeyAllocated(ctx, b.user.ID, key)
	if err != nil {
		return 0, mapiCallFailed
	}
	if !allocated {
		return 0, mapiSyncObjectGone
	}
	_, err = store.MAPIReplicaObject(ctx, b.user.ID, key)
	if err == nil {
		return 0, mapiSyncObjectGone
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return 0, mapiCallFailed
	}
	return key, 0
}

const (
	ropIDFromLongTermID        = 0x44
	ropSetReplicaMidsetDeleted = 0x93
)

func (b *mapiROPBatch) idFromLongTermID(r *mapiReader, index int, object mapiObject) []byte {
	key := r.take(24)
	if object.kind != mapiLogonObject {
		return mapiROPResult(ropIDFromLongTermID, index, mapiInvalidObject)
	}
	if r.bad || !bytes.Equal(key[:16], b.syncReplica()) {
		return mapiROPResult(ropIDFromLongTermID, index, mapiNotFound)
	}
	return binary.LittleEndian.AppendUint64(mapiROPResult(ropIDFromLongTermID, index, 0), mapiReplicaID(mapiWireCounter(key[16:22])))
}

func (b *mapiROPBatch) discardReplicaIDs(ctx context.Context, r *mapiReader, index int, object mapiObject) []byte {
	data := mapiReader{data: r.take(int(r.number(2)))}
	count := int(data.number(4))
	reply := func(code uint32) []byte { return mapiROPResult(ropSetReplicaMidsetDeleted, index, code) }
	if count < 1 || count > len(data.data)/48 || count > 512 {
		return reply(mapiBadROP)
	}
	ranges := make([]storage.MAPIReplicaRange, 0, count)
	replica := b.syncReplica()
	for range count {
		first, last := data.take(24), data.take(24)
		if data.bad || !bytes.Equal(first[:16], replica) || !bytes.Equal(last[:16], replica) {
			return reply(mapiBadROP)
		}
		ranges = append(ranges, storage.MAPIReplicaRange{
			First: mapiWireCounter(first[16:22]), Last: mapiWireCounter(last[16:22]),
		})
	}
	if len(data.data) != 0 {
		return reply(mapiBadROP)
	}
	if object.kind != mapiFolderObject {
		return reply(mapiInvalidObject)
	}
	folder := b.tree.folders[object.folder]
	if folder.shared || !b.folderAllowed(ctx, folder) {
		return reply(mapiAccessDenied)
	}
	store, ok := b.store.(interface {
		DiscardMAPIReplicaRanges(context.Context, string, []storage.MAPIReplicaRange) error
	})
	if !ok {
		return reply(mapiNotSupported)
	}
	b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) uint32 {
		err := store.DiscardMAPIReplicaRanges(ctx, b.user.ID, ranges)
		if errors.Is(err, storage.ErrUnauthorized) {
			return mapiBadROP
		}
		if err != nil {
			return mapiCallFailed
		}
		return 0
	}})
	return reply(0)
}
