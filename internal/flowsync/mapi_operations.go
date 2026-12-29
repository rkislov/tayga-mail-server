// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"time"
)

const (
	ropSetMessageReadFlag               = 0x11
	ropDeleteFolder                     = 0x1D
	ropDeleteMessages                   = 0x1E
	ropGetMessageStatus                 = 0x1F
	ropSetMessageStatus                 = 0x20
	ropSetReceiveFolder                 = 0x26
	ropSetSearchCriteria                = 0x30
	ropGetSearchCriteria                = 0x31
	ropMoveCopyMessages                 = 0x33
	ropAbortSubmit                      = 0x34
	ropMoveFolder                       = 0x35
	ropCopyFolder                       = 0x36
	ropCopyTo                           = 0x39
	ropCopyToStream                     = 0x3A
	ropCloneStream                      = 0x3B
	ropModifyPermissions                = 0x40
	ropGetOwningServers                 = 0x42
	ropPublicFolderIsGhosted            = 0x45
	ropOpenEmbeddedMessage              = 0x46
	ropSetSpooler                       = 0x47
	ropSpoolerLockMessage               = 0x48
	ropFastTransferSourceCopyMessages   = 0x4B
	ropFastTransferSourceCopyFolder     = 0x4C
	ropProgress                         = 0x50
	ropTransportNewMail                 = 0x51
	ropGetValidAttachments              = 0x52
	ropFastTransferDestinationConfigure = 0x53
	ropFastTransferDestinationPutBuffer = 0x54
	ropUpdateDeferredActionMessages     = 0x57
	ropEmptyFolder                      = 0x58
	ropLockRegionStream                 = 0x5B
	ropUnlockRegionStream               = 0x5C
	ropGetPerUserLongTermIds            = 0x60
	ropGetPerUserGuid                   = 0x61
	ropReadPerUserInformation           = 0x63
	ropWritePerUserInformation          = 0x64
	ropSetReadFlags                     = 0x66
	ropCopyProperties                   = 0x67
	ropGetReceiveFolderTable            = 0x68
	ropOptionsData                      = 0x6F
	ropSetPropertiesNoReplicate         = 0x79
	ropDeletePropertiesNoReplicate      = 0x7A
	ropTellVersion                      = 0x86
	ropHardDeleteMessages               = 0x91
	ropHardDeleteMessagesAndSubfolders  = 0x92
)

// The wire shapes are specified in MS-OXCROPS 2.2. Decoders consume
// optional fields even when the object or requested mode is not supported.
type mapiCall struct {
	*mapiROPBatch
	ctx           context.Context
	r             *mapiReader
	op, logonID   byte
	index, budget int
	handle        uint32
	object        mapiObject
	now           time.Time
}

func (c *mapiCall) result(code uint32) []byte { return mapiROPResult(c.op, c.index, code) }
func (c *mapiCall) target(i int) (uint32, mapiObject) {
	if i < 0 || 4*i+4 > len(c.indices) {
		return 0, mapiObject{}
	}
	h := binary.LittleEndian.Uint32(c.indices[4*i:])
	o := c.handles[h]
	if o.logon != c.logonID {
		return 0, mapiObject{}
	}
	return h, o
}
func (c *mapiCall) ids() []uint64 {
	count := int(c.r.number(2))
	if count > len(c.r.data)/8 {
		c.r.bad = true
		return nil
	}
	ids := make([]uint64, count)
	for i := range ids {
		ids[i] = c.r.number(8)
	}
	return ids
}
func (c *mapiCall) deferWrite(fn func(context.Context) uint32) {
	c.effects = append(c.effects, mapiWriteEffect{apply: fn})
}

func (c *mapiCall) dispatch() ([]byte, uint32) {
	switch c.op {
	case ropSetReceiveFolder, ropGetReceiveFolder, ropGetReceiveFolderTable, ropGetOwningServers, ropPublicFolderIsGhosted, ropGetPerUserLongTermIds, ropGetPerUserGuid, ropReadPerUserInformation, ropWritePerUserInformation:
		return c.storeOperation(), 0
	case ropAbortSubmit, ropSetSpooler, ropSpoolerLockMessage, ropTransportNewMail, ropOptionsData, ropTellVersion, ropProgress:
		return c.transportOperation(), 0
	case ropSetMessageReadFlag, ropDeleteMessages, ropGetMessageStatus, ropSetMessageStatus, ropMoveCopyMessages, ropEmptyFolder, ropSetReadFlags, ropHardDeleteMessages, ropHardDeleteMessagesAndSubfolders:
		return c.messageOperation(), 0
	case ropDeleteFolder, ropSetSearchCriteria, ropGetSearchCriteria, ropMoveFolder, ropCopyFolder:
		return c.folderOperation(), 0
	case ropCopyToStream, ropCloneStream, ropLockRegionStream, ropUnlockRegionStream:
		return c.streamOperation(), 0
	case ropCopyTo, ropCopyProperties, ropSetPropertiesNoReplicate, ropDeletePropertiesNoReplicate:
		return c.propertyOperation(), 0
	case ropOpenEmbeddedMessage, ropGetValidAttachments:
		return c.attachmentOperation(), 0
	case ropFastTransferSourceCopyMessages, ropFastTransferSourceCopyFolder, ropFastTransferDestinationConfigure, ropFastTransferDestinationPutBuffer:
		return c.transferOperation(), 0
	case ropModifyPermissions:
		return c.modifyPermissions(), 0
	case ropUpdateDeferredActionMessages:
		return c.updateDeferred(), 0
	default:
		// Never guess the length of a reserved operation.
		return nil, mapiNotSupported
	}
}
