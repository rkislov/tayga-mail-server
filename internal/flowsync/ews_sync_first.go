// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"

	"github.com/tayga/tms/internal/storage"
)

// Clients can abandon a paged IdOnly sync while fetching the first batch of
// headers. Reuse an immutable snapshot of exactly those IDs until the client
// returns its first token. Never advance one device's cursor for another.
const firstMailPrefix = "ews:first:"

// Used only to mint snapshots. Existing tokens are verified with the scoped
// seed in storage and remain usable after a process restart. Two writers in
// different processes cannot overwrite each other's checkpoint.
var firstMailIssuer = sync.OnceValue(storage.NewID)

func mailMAC(secret, value string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *ewsHandler) firstMailKey(ctx context.Context, user, client, folder string, items map[string]string, refresh *ewsMailRefresh) (string, error) {
	// JSON sorts map keys, so a retry sees the same checkpoint even if the
	// underlying store returns the rows in a different order.
	snapshot, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	if refresh != nil {
		// Keep the first page immutable across different recovery generations.
		encoded, err := json.Marshal(refresh)
		if err != nil {
			return "", err
		}
		snapshot = append(snapshot, encoded...)
	}
	seed := mailMAC(firstMailIssuer(), user+"\x00"+folder+"\x00"+string(snapshot))
	id := digest(seed)
	slot := firstMailPrefix + id
	prior, err := h.store.GetFlowSyncState(ctx, user, slot, folder)
	if err != nil {
		return "", err
	}
	if prior == "" {
		if err := saveCollectionState(ctx, h.store, user, slot, folder, collectionState{Key: seed, Items: items, MailRefresh: refresh}); err != nil {
			return "", err
		}
	} else if trace := traceRequestFromContext(ctx); trace != nil {
		trace.EWSFirstPageReused = true
	}
	return "p1." + id + "." + mailMAC(seed, client), nil
}

func (h *ewsHandler) firstMailSnapshot(ctx context.Context, user, client, folder, key string) (collectionState, error) {
	parts := strings.Split(key, ".")
	if len(parts) != 3 || parts[0] != "p1" || len(parts[1]) != 64 || len(parts[2]) != 64 {
		return collectionState{}, nil
	}
	saved, err := loadCollectionState(ctx, h.store, user, firstMailPrefix+parts[1], folder)
	if err != nil {
		return collectionState{}, err
	}
	if saved.Key == "" || digest(saved.Key) != parts[1] || !hmac.Equal([]byte(mailMAC(saved.Key, client)), []byte(parts[2])) {
		return collectionState{}, nil
	}
	// Begin normal per-device history using the key the client acknowledged.
	return collectionState{Key: key, Items: saved.Items, MailRefresh: saved.MailRefresh}, nil
}
