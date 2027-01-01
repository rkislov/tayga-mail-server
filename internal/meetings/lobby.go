package meetings

import (
	"slices"
	"strings"
	"time"

	"github.com/tayga/tms/internal/storage"
)

const (
	lobbyLease = 90 * time.Second
	lobbyLimit = 2 * Capacity
)

type LobbyStatus string

const (
	LobbyWaiting  LobbyStatus = "waiting"
	LobbyAdmitted LobbyStatus = "admitted"
	LobbyDeclined LobbyStatus = "declined"
)

type WaitingGuest struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	RequestedAt time.Time `json:"requested_at"`
}

type lobbyEntry struct {
	WaitingGuest
	invite  string
	status  LobbyStatus
	expires time.Time
}

func (s *Service) RequestGuestAdmission(account Account, id string, direct bool) (LobbyStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.room(account, id)
	if r == nil || account.GuestInvite == "" || r.banned[account.UserID] != "" {
		return "", ErrNotFound
	}
	if r.byUser[account.UserID] != nil {
		return "", ErrConflict
	}
	now := time.Now()
	r.pruneLobby(now)
	if entry := r.guestEntry(account, now); entry != nil {
		return entry.refresh(now), nil
	}
	if len(r.lobby) >= lobbyLimit {
		return "", ErrLimit
	}
	if r.lobby == nil {
		r.lobby = make(map[string]*lobbyEntry)
	}
	// A verified direct PIN still needs a short-lived, session-bound ticket.
	status := LobbyWaiting
	if direct {
		status = LobbyAdmitted
	}
	r.lobby[account.UserID] = &lobbyEntry{
		WaitingGuest: WaitingGuest{ID: storage.NewID(), Name: account.Name, RequestedAt: now},
		invite:       account.GuestInvite,
		status:       status,
		expires:      now.Add(lobbyLease),
	}
	return status, nil
}

func (s *Service) GuestAdmission(account Account, id string) (LobbyStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	entry := s.room(account, id).guestEntry(account, now)
	if entry == nil {
		return "", ErrLobbyExpired
	}
	return entry.refresh(now), nil
}

func (s *Service) WithdrawGuestAdmission(account Account, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.room(account, id); r.guestEntry(account, time.Now()) != nil {
		delete(r.lobby, account.UserID)
	}
}

func (s *Service) DecideGuestAdmission(account Account, id, ticketID string, decision LobbyStatus) error {
	if decision != LobbyAdmitted && decision != LobbyDeclined {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.room(account, id)
	if r == nil || account.UserID != r.owner || account.GuestInvite != "" {
		return ErrNotFound
	}
	now := time.Now()
	if host := r.byUser[account.UserID]; host == nil || !host.ready || !now.Before(host.expires) {
		return ErrNotFound
	}
	r.pruneLobby(now)
	for _, entry := range r.lobby {
		if entry.ID != ticketID {
			continue
		}
		if entry.status == decision {
			return nil
		}
		if entry.status != LobbyWaiting {
			return ErrLobbyDecided
		}
		entry.status = decision
		entry.expires = now.Add(lobbyLease)
		return nil
	}
	return ErrNotFound
}

// Lobby lookups and updates run under the service lock.
func (r *meetingRoom) guestEntry(account Account, now time.Time) *lobbyEntry {
	if r != nil && account.GuestInvite != "" {
		if entry := r.lobby[account.UserID]; entry != nil && account.GuestInvite == entry.invite && now.Before(entry.expires) {
			return entry
		}
	}
	return nil
}

func (entry *lobbyEntry) refresh(now time.Time) LobbyStatus {
	if entry.status == LobbyWaiting {
		entry.expires = now.Add(lobbyLease)
	}
	return entry.status
}

func (r *meetingRoom) pruneLobby(now time.Time) {
	for id, entry := range r.lobby {
		if !now.Before(entry.expires) {
			delete(r.lobby, id)
		}
	}
}

func (r *meetingRoom) waitingGuests(now time.Time) []WaitingGuest {
	var guests []WaitingGuest
	for _, entry := range r.lobby {
		if entry.status == LobbyWaiting && now.Before(entry.expires) {
			guests = append(guests, entry.WaitingGuest)
		}
	}
	slices.SortFunc(guests, func(a, b WaitingGuest) int {
		if order := a.RequestedAt.Compare(b.RequestedAt); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return guests
}
