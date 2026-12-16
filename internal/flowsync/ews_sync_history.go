// SPDX-License-Identifier: Apache-2.0
package flowsync

import "maps"

// An interrupted client can reopen its last durable cursor several pages
// behind the server. Keep reverse deltas, scoped by the existing user,
// client and collection key. Only the last exact reply is cached as XML.
const (
	ewsHistoryPages   = 16
	ewsHistoryChanges = 2048
)

// An empty After means this client has finished this generation. A missing
// marker means the client last synced before any recovery was requested.
type ewsMailRefresh struct {
	Generation int64
	After      string `json:",omitempty"`
}

type ewsMailDelta struct {
	Refresh *ewsMailRefresh `json:",omitempty"`
	KeyHash string
	Before  map[string]string // An empty hash means absent in this older snapshot.
}

// History is newest first. Never substitute an empty folder for an unknown
// cursor: doing so loses deletions and turns existing mail into new messages.
func (s collectionState) mailSnapshot(key string) (map[string]string, *ewsMailRefresh, bool) {
	if key == "" || s.Key == "" {
		return nil, nil, false
	}
	target := digest(key)
	for i, page := range s.MailHistory {
		if page.KeyHash != target {
			continue
		}
		items := maps.Clone(s.Items)
		if items == nil {
			items = make(map[string]string)
		}
		for _, undo := range s.MailHistory[:i+1] {
			for id, before := range undo.Before {
				if before == "" {
					delete(items, id)
				} else {
					items[id] = before
				}
			}
		}
		return items, page.Refresh, true
	}
	return nil, nil, false
}

func (s collectionState) mailHistoryAfter(next map[string]string) []ewsMailDelta {
	if s.Key == "" {
		return nil
	}
	// A resumed page can branch from an older cursor. Link it to the last
	// stored snapshot, not merely to the IDs in the outgoing response.
	before := make(map[string]string)
	for id, hash := range s.Items {
		if next[id] != hash {
			before[id] = hash
		}
	}
	for id := range next {
		if _, ok := s.Items[id]; !ok {
			before[id] = ""
		}
	}
	if len(before) > ewsHistoryChanges {
		return nil
	}
	out := []ewsMailDelta{{KeyHash: digest(s.Key), Before: before, Refresh: s.MailRefresh}}
	remaining := ewsHistoryChanges - len(before)
	for _, page := range s.MailHistory {
		if len(out) >= ewsHistoryPages || len(page.Before) > remaining {
			break
		}
		out = append(out, page)
		remaining -= len(page.Before)
	}
	return out
}
