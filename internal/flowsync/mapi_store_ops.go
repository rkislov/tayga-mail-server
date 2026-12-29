// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/tayga/tms/internal/storage"
	"maps"
	"slices"
	"strings"
)

// Mailbox-owned state outside the wire property bag. Never replicated or
// reachable through SetProperties, including for a delegate.
const (
	localReceive = 0x67ed0001 + iota
	localPerUser
	localStatus
	localSearch
)

type mapiLocalStore interface {
	mapiFolderPropertyStore
	CompareMAPILocalProperty(context.Context, string, uint64, uint32, []byte, []byte) error
}

func (b *mapiROPBatch) localState(ctx context.Context, fid uint64, tag uint32, dst any) ([]byte, uint32) {
	raw, ok := b.folderEdits[fid][tag]
	if !ok {
		db, ok := b.store.(mapiLocalStore)
		if !ok {
			return nil, mapiNotSupported
		}
		var err error
		raw, err = db.MAPIFolderProperty(ctx, b.user.ID, fid, tag)
		if errors.Is(err, storage.ErrNotFound) {
			return nil, 0
		}
		if err != nil {
			return nil, mapiCallFailed
		}
	}
	if json.Unmarshal(raw, dst) != nil {
		return nil, mapiCallFailed
	}
	return raw, 0
}
func (c *mapiCall) putState(fid uint64, tag uint32, old []byte, val any) []byte {
	data, err := json.Marshal(val)
	if err != nil || len(data) > 2<<20 {
		return c.result(mapiOutOfMemory)
	}
	db, ok := c.store.(mapiLocalStore)
	if !ok {
		return c.result(mapiNotSupported)
	}
	c.stageFolderProperties(fid, map[uint32][]byte{tag: data})
	c.deferWrite(func(ctx context.Context) uint32 {
		if err := db.CompareMAPILocalProperty(ctx, c.user.ID, fid, tag, old, data); err != nil {
			if errors.Is(err, storage.ErrMessageChanged) {
				return 0x80040109
			}
			return mapiCallFailed
		}
		return 0
	})
	return c.result(0)
}

type mapiRoute struct {
	Class    string
	Folder   uint64
	Modified []byte
}
type mapiPerUser struct{ GUID, Data []byte }
type mapiPerUserWrite struct {
	key string
	mapiPerUser
}

func validMAPIClass(s string) bool {
	if strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.Contains(s, "..") || len(s) > 254 {
		return false
	}
	for _, ch := range s {
		if ch < 32 || ch > 126 {
			return false
		}
	}
	return true
}
func (c *mapiCall) storeOperation() []byte {
	r := c.r
	var fid, off, limit, finished uint64
	var class string
	var guid, id, data []byte
	switch c.op {
	case ropPublicFolderIsGhosted, ropGetOwningServers:
		fid = r.number(8)
	case ropSetReceiveFolder:
		fid = r.number(8)
		fallthrough
	case ropGetReceiveFolder:
		class = r.ascii(255)
	case ropGetPerUserLongTermIds:
		guid = r.take(16)
	case ropGetPerUserGuid:
		id = r.take(24)
	case ropReadPerUserInformation:
		id = r.take(24)
		r.number(1)
		off = r.number(4)
		limit = r.number(2)
	case ropWritePerUserInformation:
		id = r.take(24)
		finished = r.number(1)
		off = r.number(4)
		data = r.take(int(r.number(2)))
		if off == 0 {
			guid = r.take(16)
		}
	}
	if r.bad || c.object.kind != mapiLogonObject {
		return c.result(mapiInvalidObject)
	}
	root := c.tree.special[0]
	switch c.op {
	case ropPublicFolderIsGhosted:
		// MS-OXCSTOR 3.2.5.7. A delegated mailbox is still a private logon.
		return append(c.result(0), 0)
	case ropGetOwningServers:
		if !c.folderAllowed(c.ctx, c.tree.folders[fid]) {
			return c.result(mapiNotFound)
		}
		// MS-OXCSTOR 3.2.5.6 permits an authoritative answer on private
		// logons. Tayga shares and delegated folders have one local store.
		f := c.tree.folders[fid]
		if f.mailbox == "" && f.collection == "" {
			return c.result(mapiNotSupported)
		}
		return mapiASCII(append(c.result(0), 1, 0, 1, 0), mapiServerDN)
	case ropSetReceiveFolder, ropGetReceiveFolder, ropGetReceiveFolderTable:
		if !validMAPIClass(class) {
			return c.result(mapiInvalidParameter)
		}
		routes := map[string]mapiRoute{}
		old, code := c.localState(c.ctx, root, localReceive, &routes)
		if code != 0 {
			return c.result(code)
		}
		if old == nil {
			for _, s := range []string{"", "IPM", "REPORT.IPM"} {
				routes[s] = mapiRoute{s, c.tree.special[4], make([]byte, 8)}
			}
		}
		key := strings.ToUpper(class)
		if c.op == ropSetReceiveFolder {
			if key == "IPM" || key == "REPORT.IPM" {
				return c.result(mapiAccessDenied)
			}
			if fid == 0 {
				if key == "" {
					return c.result(mapiCallFailed)
				}
				delete(routes, key)
			} else {
				f := c.tree.folders[fid]
				if f.shared || f.mailbox == "" || f.kind != kindMail {
					return c.result(mapiAccessDenied)
				}
				routes[key] = mapiRoute{class, fid, mapiFileTime(c.now)}
			}
			if len(routes) > 256 {
				return c.result(mapiOutOfMemory)
			}
			return c.putState(root, localReceive, old, routes)
		}
		for k, v := range routes {
			if _, ok := c.tree.folders[v.Folder]; !ok {
				delete(routes, k)
			}
		}
		if _, ok := routes[""]; !ok {
			routes[""] = mapiRoute{"", c.tree.special[4], make([]byte, 8)}
		}
		if c.op == ropGetReceiveFolderTable {
			out := binary.LittleEndian.AppendUint32(c.result(0), uint32(len(routes)))
			for _, k := range slices.Sorted(maps.Keys(routes)) {
				v := routes[k]
				out = binary.LittleEndian.AppendUint64(append(out, 0), v.Folder)
				out = append(mapiASCII(out, v.Class), v.Modified...)
			}
			return out
		}
		for {
			if v, ok := routes[key]; ok {
				return mapiASCII(binary.LittleEndian.AppendUint64(c.result(0), v.Folder), v.Class)
			}
			key = key[:max(0, strings.LastIndexByte(key, '.'))]
		}
	}

	// MS-OXCSTOR 3.2.5.10-13. Only the last segment commits the IDSET.
	state := map[string]mapiPerUser{}
	old, code := c.localState(c.ctx, root, localPerUser, &state)
	if code != 0 {
		return c.result(code)
	}
	key := hex.EncodeToString(id)
	v, exists := state[key]
	switch c.op {
	case ropGetPerUserLongTermIds:
		out := append(c.result(0), 0, 0)
		for _, k := range slices.Sorted(maps.Keys(state)) {
			if bytes.Equal(state[k].GUID, guid) {
				wire, err := hex.DecodeString(k)
				if err != nil || len(wire) != 24 {
					return c.result(mapiCallFailed)
				}
				out = append(out, wire...)
			}
		}
		binary.LittleEndian.PutUint16(out[6:], uint16((len(out)-8)/24))
		return out
	case ropGetPerUserGuid:
		if !exists {
			return c.result(mapiNotFound)
		}
		return append(c.result(0), v.GUID...)
	case ropReadPerUserInformation:
		if off > uint64(len(v.Data)) {
			return c.result(mapiCallFailed)
		}
		if limit == 0 {
			limit = 0x1000
		}
		n := min(int(limit), max(c.budget-9, 0), len(v.Data)-int(off))
		out := binary.LittleEndian.AppendUint16(append(c.result(0), byte(bool01(int(off)+n == len(v.Data)))), uint16(n))
		return append(out, v.Data[int(off):int(off)+n]...)
	}
	obj := c.object
	prev := obj.perUser
	obj.perUser = nil
	c.handles[c.handle] = obj
	if off == 0 {
		prev = &mapiPerUserWrite{key: key, mapiPerUser: mapiPerUser{GUID: bytes.Clone(guid)}}
	}
	if prev == nil || prev.key != key || uint64(len(prev.Data)) != off {
		return c.result(mapiCallFailed)
	}
	if len(prev.Data)+len(data) > 256<<10 {
		return c.result(mapiOutOfMemory)
	}
	next := *prev
	next.Data = append(bytes.Clone(prev.Data), data...)
	if finished == 0 {
		obj.perUser = &next
		c.handles[c.handle] = obj
		return c.result(0)
	}
	if _, ok := mapiDecodeIDSet(next.Data, next.GUID); !ok {
		return c.result(0x8004011b)
	}
	state[key] = next.mapiPerUser
	return c.putState(root, localPerUser, old, state)
}
