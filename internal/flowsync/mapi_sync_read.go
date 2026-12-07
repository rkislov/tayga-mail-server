// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
)

const (
	ropSyncOpenCollector = 0x7e
	ropSyncImportRead    = 0x80
)

type mapiReadStore interface {
	ApplyMAPIReadStates(context.Context, string, string, map[string]bool) error
}

func (b *mapiROPBatch) syncOpenCollector(ctx context.Context, r *mapiReader, object mapiObject) []byte {
	output, contents := int(r.number(1)), r.number(1)
	if object.kind != mapiFolderObject {
		return mapiROPResult(ropSyncOpenCollector, output, mapiInvalidObject)
	}
	folder := b.tree.folders[object.folder]
	if contents > 1 || !b.folderAllowed(ctx, folder) || contents == 0 && folder.shared {
		return mapiROPResult(ropSyncOpenCollector, output, mapiNotSupported)
	}
	kind := byte(mapiSyncHierarchy)
	if contents == 1 {
		kind = mapiSyncContents
	}
	s := &mapiSyncContext{kind: kind, collector: true}
	return mapiROPResult(ropSyncOpenCollector, output, b.addSyncHandle(output, object, s))
}

func (b *mapiROPBatch) syncImportReadStates(r *mapiReader, index int, object mapiObject) []byte {
	wire := mapiReader{data: r.take(int(r.number(2)))}
	if object.kind != mapiSyncObject || !object.sync.collector || object.sync.kind != mapiSyncContents || object.sync.upload.tag != 0 {
		return mapiROPResult(ropSyncImportRead, index, mapiInvalidObject)
	}
	store, ok := b.store.(mapiReadStore)
	if !ok {
		return mapiROPResult(ropSyncImportRead, index, mapiNotSupported)
	}
	if len(wire.data) == 0 {
		return mapiROPResult(ropSyncImportRead, index, mapiBadROP)
	}
	replica := b.syncReplica()
	read := make(map[uint64]bool)
	for len(wire.data) != 0 && !wire.bad {
		key := wire.take(int(wire.number(2)))
		state := wire.number(1)
		if len(key) != 22 || wire.bad || state > 1 {
			return mapiROPResult(ropSyncImportRead, index, mapiBadROP)
		}
		if bytes.Equal(key[:16], replica) {
			read[mapiWireCounter(key[16:])] = state == 1
		}
	}
	folder := b.tree.folders[object.folder]
	if folder.shared || folder.mailbox == "" {
		return mapiROPResult(ropSyncImportRead, index, mapiAccessDenied)
	}
	if len(read) != 0 {
		b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) uint32 {
			messages, err := b.store.ListMessages(ctx, folder.mailbox)
			if err != nil {
				return mapiCallFailed
			}
			if len(messages) > mapiSyncMaxObjects {
				return mapiOutOfMemory
			}
			updates := make(map[string]bool, len(read))
			for _, msg := range messages {
				id := b.messageID(msg.ID)
				if state, exists := read[mapiGlobalCounter(id)]; exists {
					updates[msg.ID] = state
				}
			}
			if err := store.ApplyMAPIReadStates(ctx, b.user.ID, folder.mailbox, updates); err != nil {
				return mapiCallFailed
			}
			return 0
		}})
	}
	return mapiROPResult(ropSyncImportRead, index, 0)
}
