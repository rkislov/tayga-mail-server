// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/tayga/tms/internal/storage"
)

// MS-OXCFXICS 2.2.1.2.7 and 3.1.5.3. An ICS upload has a client CK,
// independent of the internal change number used to advance CNSETSEENFAI.
// A subsequent direct edit gets a local CK. Keep the two protected fields
// in the revision, never in the editable or transferable property bag.
func (b *mapiROPBatch) decodeAssociated(row storage.MAPIAssociated, normal bool) (*associatedEdit, bool) {
	a := &associatedEdit{normal: normal, key: row.Key, modified: time.UnixMilli(row.Modified)}
	if row.Key == 0 || row.Counter == 0 || json.Unmarshal(row.Values, &a.values) != nil || a.values == nil {
		return nil, false
	}
	if v := row.ImportedVersion; len(v) > 0 {
		if len(v) < 25 || len(v) > 32 {
			return nil, false
		}
		modified := mapiReadFileTime(v[:8])
		ck := v[8:]
		pcl, valid := mapiReadPCL(row.Lineage)
		if modified == nil || modified.UnixMilli() != row.Modified || !valid ||
			bytes.Equal(ck[:16], b.syncReplica()) || !bytes.Equal(pcl[[16]byte(ck[:16])], ck) {
			return nil, false
		}
		a.changeKey = ck
		a.modified = *modified
	} else if row.Initial && !normal && len(row.Lineage) >= 18 && len(row.Lineage) <= 25 && int(row.Lineage[0]) == len(row.Lineage)-1 && !bytes.Equal(row.Lineage[1:17], b.syncReplica()) {
		// Before explicit CK persistence only the initial revision with a
		// single foreign SizedXid is unambiguous. Never guess from a later PCL.
		a.changeKey = row.Lineage[1:]
	}
	return a, true
}

func mapiCurrentChange(replica []byte, counter uint64, foreign []byte) []byte {
	if len(foreign) != 0 {
		return foreign
	}
	return mapiXID(replica, counter)
}

// MS-OXCFXICS 3.1.5.6.1 compares entire predecessor sets, not just
// the last writer. Reject invalid or future counters for our namespace.
func (b *mapiROPBatch) checkAssociatedHistory(incoming, seen mapiPCL, counter uint64) uint32 {
	if local := incoming[[16]byte(b.syncReplica())]; local != nil && (len(local) != 22 || mapiWireCounter(local[16:]) > counter) {
		return mapiBadROP
	}
	if seen.includesAll(incoming) {
		return mapiSyncIgnore
	}
	if !incoming.includesAll(seen) {
		return mapiSyncConflict
	}
	return 0
}
