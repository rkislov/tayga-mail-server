// SPDX-License-Identifier: Apache-2.0
package meetingmedia

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/google/uuid"
)

type Inventory struct {
	Peers []InventoryPeer `json:"peers"`
}

type InventoryPeer struct {
	ID    string `json:"id"`
	Slot  int    `json:"slot"`
	Ready bool   `json:"ready"`
}

// Inventory is a read of the already acknowledged generation. Never call
// Advance here: observing an SFU restart must not hide a lost generation.
func (c Client) Inventory(ctx context.Context, room string) (Inventory, error) {
	id, err := uuid.Parse(room)
	if err != nil || id == uuid.Nil || id.String() != room || c.Generation < 1 {
		return Inventory{}, ErrInvalid
	}
	res, err := c.Request(ctx, http.MethodGet, room+"/inventory", nil)
	if err != nil {
		return Inventory{}, err
	}
	defer res.Body.Close()
	var wire struct {
		Peers []struct {
			ID    string `json:"id"`
			Slot  *int   `json:"slot"`
			Ready *bool  `json:"ready"`
		} `json:"peers"`
	}
	limited := &io.LimitedReader{R: res.Body, N: 256 << 10}
	dec := json.NewDecoder(limited)
	if res.StatusCode != http.StatusOK || dec.Decode(&wire) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || limited.N == 0 || wire.Peers == nil || len(wire.Peers) > MaxAudience {
		return Inventory{}, ErrUnavailable
	}
	out := Inventory{Peers: make([]InventoryPeer, 0, len(wire.Peers))}
	ids := map[string]bool{}
	slots := map[int]bool{}
	for _, p := range wire.Peers {
		session, err := uuid.Parse(p.ID)
		if err != nil || session == uuid.Nil || session.String() != p.ID || ids[p.ID] || p.Slot == nil || p.Ready == nil || *p.Slot < -1 || *p.Slot >= MaxStageSize || *p.Slot >= 0 && slots[*p.Slot] {
			return Inventory{}, ErrUnavailable
		}
		ids[p.ID] = true
		slots[*p.Slot] = true
		out.Peers = append(out.Peers, InventoryPeer{p.ID, *p.Slot, *p.Ready})
	}
	return out, nil
}
