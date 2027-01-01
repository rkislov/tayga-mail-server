// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

const clusterSnapshotVersion = 1

var errClusterSnapshot = errors.New("invalid or incompatible meeting snapshot")

// Persist only room state. Clients, TURN credentials and HTTP transports belong
// to the restoring coordinator. GuestInvite contains the calendar invite hash.
type clusterRoomSnapshot struct {
	Effect     string                  `json:"effect,omitempty"`
	Record     recordingState          `json:"record,omitzero"`
	Restores   []restorePart           `json:"restores,omitempty"`
	Shards     []string                `json:"shards,omitempty"`
	Version    int                     `json:"version"`
	Tenant     string                  `json:"tenant"`
	ID         string                  `json:"id"`
	Owner      string                  `json:"owner"`
	Title      string                  `json:"title"`
	Expires    time.Time               `json:"expires"`
	Started    time.Time               `json:"started,omitzero"`
	EmptySince time.Time               `json:"empty_since"`
	Webinar    bool                    `json:"webinar"`
	Speakers   []string                `json:"speakers"` // index i occupies slot i+1
	MediaSlots int                     `json:"media_slots"`
	Stage      string                  `json:"stage,omitempty"`
	Members    []clusterMemberSnapshot `json:"members"`
	Lobby      []clusterLobbySnapshot  `json:"lobby"`
	Banned     map[string]string       `json:"banned,omitempty"`
}

type clusterMemberSnapshot struct {
	Channels    *meetingmedia.AudioChannels `json:"audio_channels,omitempty"`
	Windows     int                         `json:"video_windows,omitempty"`
	ID          string                      `json:"id"`
	User        string                      `json:"user"`
	Name        string                      `json:"name"`
	GuestInvite string                      `json:"invite_hash,omitempty"`
	JoinKey     string                      `json:"join_key_hash,omitempty"`
	Expires     time.Time                   `json:"expires"`
	Slot        *int                        `json:"slot"` // distinguish a missing slot from the host's slot zero
	Origin      string                      `json:"origin"`
	Ready       bool                        `json:"ready"`
	Reconnect   bool                        `json:"reconnect,omitempty"`
	State       MediaState                  `json:"state"`
}

type clusterLobbySnapshot struct {
	WaitingGuest
	User    string      `json:"user"`
	Invite  string      `json:"invite_hash"`
	Status  LobbyStatus `json:"status"`
	Expires time.Time   `json:"expires"`
}

// The caller owns an isolated room while a command is in progress. Stable
// ordering keeps a read-only round trip byte-identical across coordinators.
func encodeClusterRoom(r *meetingRoom) ([]byte, error) {
	if r == nil || r.reserved != (len(r.members) != 0) || r.reserved && r.stage == nil {
		return nil, errClusterSnapshot
	}
	snap := clusterRoomSnapshot{Record: r.record, Restores: r.restores,
		Banned:  r.banned,
		Version: clusterSnapshotVersion, Tenant: r.tenant, ID: r.id, Owner: r.owner, Title: r.title,
		Effect: r.effect, Expires: r.expires.UTC(), Started: r.started.UTC(), EmptySince: r.emptySince.UTC(), Webinar: r.webinar, MediaSlots: r.mediaSlots,
		Speakers: make([]string, len(r.speakers)), Members: make([]clusterMemberSnapshot, 0, len(r.members)),
		Lobby: make([]clusterLobbySnapshot, 0, len(r.lobby)),
	}
	if r.stage != nil {
		snap.Stage = r.stage.client.Origin
		for _, n := range r.shards {
			snap.Shards = append(snap.Shards, n.client.Origin)
		}
	}
	for email, slot := range r.speakers {
		if email == "" || slot < 1 || slot > len(snap.Speakers) || snap.Speakers[slot-1] != "" {
			return nil, errClusterSnapshot
		}
		snap.Speakers[slot-1] = email
	}
	for _, id := range slices.Sorted(maps.Keys(r.members)) {
		p := r.members[id]
		if p == nil || p.id != id || p.node == nil || p.negotiating {
			return nil, errClusterSnapshot
		}
		snap.Members = append(snap.Members, clusterMemberSnapshot{
			ID: id, User: p.user, Name: p.name, GuestInvite: p.guestInvite, Expires: p.expires.UTC(),
			Slot: &p.slot, Origin: p.node.client.Origin, Ready: p.ready, Reconnect: p.reconnect, State: p.state, JoinKey: p.joinKey, Windows: p.windows, Channels: p.channels,
		})
	}
	for _, user := range slices.Sorted(maps.Keys(r.lobby)) {
		entry := r.lobby[user]
		if entry == nil {
			return nil, errClusterSnapshot
		}
		guest := entry.WaitingGuest
		guest.RequestedAt = guest.RequestedAt.UTC()
		snap.Lobby = append(snap.Lobby, clusterLobbySnapshot{
			WaitingGuest: guest, User: user, Invite: entry.invite, Status: entry.status, Expires: entry.expires.UTC(),
		})
	}
	return json.Marshal(snap)
}

// decodeClusterRoom prepares the request-local service for one room only.
// Validate the full snapshot before allocating contexts or changing counters.
// Leave expired entries to reap so that cleanup also accounts for old leases.
func (s *Service) decodeClusterRoom(data []byte, tenant, id, owner string) (*meetingRoom, error) {
	var snap clusterRoomSnapshot
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if s.ctx == nil || !utf8.Valid(data) || dec.Decode(&snap) != nil || dec.Decode(new(json.RawMessage)) != io.EOF ||
		!validEffect(snap.Effect) || !snap.Record.valid() || !validRestores(snap.Restores, snap.Record) || snap.Version != clusterSnapshotVersion || tenant == "" || id == "" || owner == "" ||
		snap.Tenant != tenant || snap.ID != id || snap.Owner != owner || snap.Title == "" ||
		snap.Expires.IsZero() || snap.EmptySince.IsZero() || snap.MediaSlots < 1 || snap.MediaSlots > meetingmedia.MaxStageSize ||
		snap.Members == nil || snap.Lobby == nil || len(snap.Lobby) > lobbyLimit || snap.Speakers == nil ||
		snap.Webinar && (snap.MediaSlots != meetingmedia.WebinarStageSize || len(snap.Speakers) >= snap.MediaSlots) ||
		!snap.Webinar && len(snap.Speakers) != 0 {
		return nil, errClusterSnapshot
	}
	nodes := make(map[string]*mediaNode, len(s.nodes))
	for _, n := range s.nodes {
		if n == nil || n.client.Origin == "" || nodes[n.client.Origin] != nil {
			return nil, errClusterSnapshot
		}
		nodes[n.client.Origin] = n
	}
	r := &meetingRoom{effect: snap.Effect, record: snap.Record, restores: snap.Restores,
		banned: snap.Banned,
		tenant: tenant, id: id, owner: owner, title: snap.Title, expires: snap.Expires, started: snap.Started, emptySince: snap.EmptySince,
		webinar: snap.Webinar, mediaSlots: snap.MediaSlots, stage: nodes[snap.Stage], reserved: len(snap.Members) != 0,
		speakers: make(map[string]int), members: make(map[string]*member), byUser: make(map[string]*member), lobby: make(map[string]*lobbyEntry),
	}
	if len(snap.Members) > r.capacity() || (snap.Stage != "" || r.reserved) && r.stage == nil {
		return nil, errClusterSnapshot
	}
	if len(snap.Shards) > 0 {
		if len(snap.Shards) < 2 || len(snap.Shards) > 8 || !r.reserved || r.webinar || r.mediaSlots <= meetingmedia.StageSize || snap.Shards[0] != snap.Stage {
			return nil, errClusterSnapshot
		}
		for _, origin := range snap.Shards {
			n := nodes[origin]
			if n == nil || slices.Contains(r.shards, n) {
				return nil, errClusterSnapshot
			}
			r.shards = append(r.shards, n)
		}
	}
	for i, email := range snap.Speakers {
		if email == "" || strings.ToLower(strings.TrimSpace(email)) != email || r.speakers[email] != 0 {
			return nil, errClusterSnapshot
		}
		r.speakers[email] = i + 1
	}
	used := make(map[*mediaNode]int)
	for _, m := range snap.Members {
		if !m.Channels.Valid() || snap.Webinar && m.Channels != nil || !validSnapshotID(m.ID) || m.User == "" || m.Expires.IsZero() || m.Slot == nil || nodes[m.Origin] == nil ||
			r.members[m.ID] != nil || r.byUser[m.User] != nil || m.User == owner && m.GuestInvite != "" ||
			strings.HasPrefix(m.User, "guest:") && m.GuestInvite == "" {
			return nil, errClusterSnapshot
		}
		p := &member{id: m.ID, user: m.User, name: m.Name, expires: m.Expires, guestInvite: m.GuestInvite,
			node: nodes[m.Origin], ready: m.Ready, reconnect: m.Reconnect, slot: *m.Slot, state: m.State, joinKey: m.JoinKey, windows: m.Windows, channels: m.Channels}
		if !meetingmedia.ValidVideoWindows(r.mediaSlots, p.windows) || p.ready && p.reconnect || p.slot < -1 || p.slot >= r.stageSize() || !r.webinar && p.slot < 0 ||
			r.webinar && (p.user == owner) != (p.slot == 0) {
			return nil, errClusterSnapshot
		}
		if p.slot < 0 {
			used[p.node]++
		} else {
			if p.node != r.nodeForSlot(p.slot) || r.slots[p.slot] != nil {
				return nil, errClusterSnapshot
			}
			r.slots[p.slot] = p
		}
		if p.ready {
			r.ready++
		}
		r.members[p.id], r.byUser[p.user] = p, p
	}
	if r.record.Status == "recording" || r.record.Status == "processing" {
		host := r.members[r.record.Owner]
		if !r.organizer(host) || (!host.ready && !(host.reconnect && r.record.Pending)) {
			return nil, errClusterSnapshot
		}
	}
	tickets := make(map[string]bool)
	for _, e := range snap.Lobby {
		if !validSnapshotID(e.ID) || tickets[e.ID] || e.User == "" || e.User == owner || e.Invite == "" ||
			r.byUser[e.User] != nil || r.lobby[e.User] != nil || e.RequestedAt.IsZero() || !e.Expires.After(e.RequestedAt) ||
			(e.Status != LobbyWaiting && e.Status != LobbyDeclined && e.Status != LobbyAdmitted) {
			return nil, errClusterSnapshot
		}
		tickets[e.ID] = true
		r.lobby[e.User] = &lobbyEntry{WaitingGuest: e.WaitingGuest, invite: e.Invite, status: e.Status, expires: e.Expires}
	}
	for user, session := range r.banned {
		if user == "" || user == owner || !validSnapshotID(session) || r.byUser[user] != nil || r.lobby[user] != nil || r.members[session] != nil {
			return nil, errClusterSnapshot
		}
	}
	for _, n := range s.nodes {
		cost := used[n]
		cost += r.nodeReservation(n)
		if cost > n.capacity {
			return nil, errClusterSnapshot
		}
	}
	for _, n := range s.nodes {
		n.used, n.reserved = used[n], r.nodeReservation(n)
	}
	for _, p := range r.members {
		p.ctx, p.cancel = context.WithCancel(s.ctx)
	}
	return r, nil
}

func validSnapshotID(id string) bool {
	v, err := uuid.Parse(id)
	return err == nil && v != uuid.Nil && v.String() == id
}
