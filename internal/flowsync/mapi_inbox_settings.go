// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"

	"github.com/tayga/tms/internal/storage"
)

const listSettingsClass = "IPM.Configuration.MessageListSettings"

// A failed read-back after SaveChanges used to leave multiple unpopulated
// settings messages with distinct MIDs. Resolve these in the folder view,
// not by destroying property bags or reassigning identities. OpenMessage on
// an old MID can still finish a cached edit: a populated row is never hidden.
type inboxSettings struct {
	keep      uint64
	redundant mapiIDSet
	count     int
}

// Prefer actual settings. Among equivalent empty objects use creation
// time (MS-OXOCFG 3.2.4.1), then stable MID. Re-saving a blank object
// must not change the winner and resurrect a previously retired MID.
// Never infer that arbitrary IPM.Configuration items or named views match.
func (b *mapiROPBatch) inboxSettings(fid uint64, rows []storage.MAPIAssociated) inboxSettings {
	if len(rows) < 2 || fid == 0 || b.tree == nil || fid != b.tree.special[4] || b.tree.folders[fid].shared {
		return inboxSettings{}
	}
	class := mapiUnicode(nil, listSettingsClass)
	encoded := []byte(base64.StdEncoding.EncodeToString(class))
	var created uint64
	var populated bool
	var result inboxSettings
	var empty []uint64
	for i := range rows {
		row := &rows[i]
		// Values is a JSON property bag of base64 bytes. Avoid decoding
		// unrelated rule and view payloads on every folder status read.
		if !bytes.Contains(row.Values, encoded) {
			continue
		}
		var props map[uint32][]byte
		if json.Unmarshal(row.Values, &props) != nil || !bytes.Equal(props[0x001a001f], class) {
			continue
		}
		if !emptyListSettings(props) {
			populated = true
			continue
		}
		empty = append(empty, row.Key)
		stamp := ^uint64(0)
		if t := props[0x30070040]; len(t) == 8 {
			stamp = binary.LittleEndian.Uint64(t)
		}
		if result.keep == 0 || stamp < created || stamp == created && row.Key < result.keep {
			result.keep, created = row.Key, stamp
		}
	}
	if populated {
		result.keep = 0 // No empty placeholder needed. Preserve every populated row.
	}
	for _, k := range empty {
		if k != result.keep {
			result.redundant = append(result.redundant, mapiIDRange{k, k})
			result.count++
		}
	}
	result.redundant = mapiNormalizeIDSet(result.redundant)
	return result
}

// Require an explicit zero stream mask AND an allowlist of envelope
// properties. A dictionary, XML, binary stream or any unknown field wins
// over an empty mask, even if a client forgot to set the corresponding bit.
func emptyListSettings(props map[uint32][]byte) bool {
	if !bytes.Equal(props[0x7c060003], mapiWords(0)) {
		return false
	}
	for tag := range props {
		switch tag {
		case 0x0e0b0102:
			if !bytes.Equal(props[tag], mapiBinaryProperty(nil)) {
				return false
			}
		case 0x00170003, 0x001a001f, 0x00360003, 0x003d001f, 0x0e070003, 0x0e1d001f, 0x0e1f000b,
			0x30070040, 0x300b0102, 0x3ffa001f, 0x7c060003:
		default:
			return false
		}
	}
	return true
}
