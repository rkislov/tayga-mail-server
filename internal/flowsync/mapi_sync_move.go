// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"errors"

	"github.com/tayga/tms/internal/storage"
)

const ropSyncImportMove = 0x78

type mapiReplicaMover interface {
	MoveMessageContent(context.Context, *storage.Message, string, string, int64, bool) (*storage.Message, error)
}

func (b *mapiROPBatch) syncImportMove(r *mapiReader, index int, collector uint32, object mapiObject) []byte {
	// Source FID, source MID, predecessors, destination MID and client change key.
	values := make([][]byte, 5)
	for i := range values {
		values[i] = r.take(int(r.number(4)))
	}
	reply := func(code uint32) []byte { return mapiROPResult(ropSyncImportMove, index, code) }
	if object.kind != mapiSyncObject || !object.sync.collector || object.sync.kind != mapiSyncContents ||
		object.sync.upload.tag != 0 {
		return reply(mapiInvalidObject)
	}
	replica := b.syncReplica()
	for _, i := range []int{0, 1, 3} {
		key := values[i]
		if len(key) != 22 || !bytes.Equal(key[:16], replica) {
			return reply(mapiNotSupported)
		}
	}
	client, ok := mapiReadPCL(values[2])
	if !ok || !client.include(values[4]) || bytes.Equal(values[4][:16], replica) {
		return reply(mapiBadROP)
	}
	sourceFID := mapiReplicaID(mapiWireCounter(values[0][16:]))
	srcKey, dstKey := mapiWireCounter(values[1][16:]), mapiWireCounter(values[3][16:])
	draft := func(ctx context.Context) uint32 {
		lock := b.syncLock()
		lock.Lock()
		defer lock.Unlock()
		return b.commitSyncMove(ctx, sourceFID, srcKey, dstKey, collector, object.folder, client)
	}
	b.effects = append(b.effects, mapiWriteEffect{apply: draft})
	return append(reply(0), make([]byte, 8)...)
}

func (b *mapiROPBatch) commitSyncMove(ctx context.Context, sourceFID, srcKey, dstKey uint64, collector uint32,
	destinationFID uint64, client mapiPCL,
) uint32 {
	replicaStore, ok := b.store.(mapiReplicaStore)
	versions, hasVersions := b.store.(mapiLineageStore)
	mover, canMove := b.store.(mapiReplicaMover)
	if !ok || !hasVersions || !canMove {
		return mapiNotSupported
	}
	tree, err := loadMAPIFolders(ctx, b.store, b.user)
	if err != nil {
		return mapiCallFailed
	}
	from, dst := tree.folders[sourceFID], tree.folders[destinationFID]
	if from.fid == 0 || dst.fid == 0 || from == dst || from.shared || dst.shared ||
		from.kind != kindMail || dst.kind != kindMail || dst.fid == tree.special[5] {
		return mapiAccessDenied
	}
	already, err := replicaStore.MAPIReplicaObject(ctx, b.user.ID, dstKey)
	if err == nil {
		if already.Kind == "message" && already.Active && already.SourceKey == srcKey {
			moved, err := b.store.GetMessageByID(ctx, already.ID)
			if err == nil && moved.MailboxID == dst.mailbox {
				return mapiSyncIgnore
			}
		}
		return mapiSyncObjectGone
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return mapiCallFailed
	}
	// Outlook can report a move after a direct send without ever saving
	// the source in Outbox. A missing source needs a copy, not an ACL change.
	if from.mailbox == "" {
		return mapiSyncObjectGone
	}
	allocated, err := replicaStore.MAPIReplicaKeyAllocated(ctx, b.user.ID, dstKey)
	if err != nil {
		return mapiCallFailed
	}
	if !allocated {
		return mapiSyncObjectGone
	}
	remote, err := versions.MAPISyncObserved(ctx, b.user.ID, mapiSyncScope(mapiSyncContents, from.fid), srcKey)
	if errors.Is(err, storage.ErrNotFound) {
		return mapiSyncObjectGone
	}
	if err != nil {
		return mapiCallFailed
	}
	current, err := b.store.GetMessageByID(ctx, remote.ID)
	if errors.Is(err, storage.ErrNotFound) || err == nil && current.MailboxID != from.mailbox {
		return mapiSyncObjectGone
	}
	if err != nil {
		return mapiCallFailed
	}
	server, valid := mapiReadPCL(remote.Lineage)
	if !valid || !server.include(mapiXID(b.syncReplica(), remote.Counter)) {
		return mapiCallFailed
	}
	if storage.MAPIMessageRevision(current) != remote.Revision || !client.includesAll(server) {
		return mapiSyncConflict
	}
	chain := client.marshal()
	if len(chain) > mapiMaxPCLBytes-25 {
		return mapiOutOfMemory
	}
	if dst.mailbox == "" {
		name := "Trash"
		if dst.fid == tree.special[6] {
			name = "Sent"
		} else if dst.fid != tree.special[7] {
			return mapiAccessDenied
		}
		if b.mail == nil {
			return mapiAccessDenied
		}
		path, err := b.mail.EnsureFolder(b.user.Email, name)
		if err != nil {
			return mapiCallFailed
		}
		box, err := b.store.EnsureMailbox(ctx, b.user.ID, name, path)
		if err != nil {
			return mapiCallFailed
		}
		dst.mailbox = box.ID
	}
	receipt := storage.MAPIReplicaImport{
		User: b.user.ID, Kind: "message", ID: current.ID, Key: dstKey, SourceKey: srcKey,
		Lineage: chain, Scope: mapiSyncScope(mapiSyncContents, dst.fid), Read: storage.HasFlag(current.Flags, `\Seen`),
	}
	if _, err := mover.MoveMessageContent(storage.WithMAPIReplicaImport(ctx, receipt), current,
		dst.mailbox, current.FilePath, current.Size, current.Archived); err != nil {
		if errors.Is(err, storage.ErrMessageChanged) {
			return mapiSyncConflict
		}
		return mapiCallFailed
	}
	if b.cachedMessages == nil {
		b.cachedMessages = make(map[string]uint64)
	}
	b.cachedMessages[current.ID] = dstKey
	delete(b.messages, mapiReplicaID(srcKey))
	b.rememberObject(dst.fid, current.ID)
	b.bindMailFolder(dst.fid, dst.mailbox)
	b.acknowledgeSyncImport(ctx, mapiObject{imported: &mapiImport{
		scope: receipt.Scope, collector: collector, before: storage.MAPISyncObserved{ID: current.ID}, create: &receipt,
	}})
	return 0
}

func (pcl mapiPCL) includesAll(other mapiPCL) bool {
	for _, change := range other {
		if !pcl.contains(change) {
			return false
		}
	}
	return true
}
