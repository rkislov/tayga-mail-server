package sipserver

import (
	"context"
	"time"

	"github.com/tayga/tms/internal/storage"
)

// Called with s.mu held. A delayed callback from an old registration must
// never delete a newly authenticated registration for the same extension.
func (s *Server) trackRegistration(u *storage.User, key string, reg *registration) {
	if s.directory == nil || u.AuthSource != "ldap" {
		return
	}
	reg.sessionID = s.directory.TrackSession(u, "SIP", reg.source, reg.transport, storage.NewID(), true, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if current, ok := s.registrations[key]; ok && current.sessionID == reg.sessionID {
			delete(s.registrations, key)
		}
		return nil
	})
}

func (s *Server) forgetRegistration(reg registration) {
	if reg.sessionID != "" && s.directory != nil {
		s.directory.ForgetSession(reg.sessionID)
	}
}

// Calls can outlive a REGISTER. Tie the lifetime of the media relay to
// both directory accounts, including a queue agent or a pickup recipient.
func (s *Server) trackCall(record *storage.SIPCall) (<-chan struct{}, func()) {
	if s.directory == nil {
		return nil, func() {}
	}
	ctx, cancel := context.WithCancel(s.ctx)
	forget := s.trackDirectoryUsers(cancel, record.CallerID, record.CalleeID)
	return ctx.Done(), func() { forget(); cancel() }
}

func (s *Server) trackDirectoryUsers(cancel context.CancelFunc, users ...string) func() {
	if s.directory == nil {
		return func() {}
	}
	ctx, stop := context.WithTimeout(s.ctx, 3*time.Second)
	defer stop()
	var tracked []string
	for _, id := range users {
		if id == "" {
			continue
		}
		u, err := s.store.GetUserByID(ctx, id)
		if err != nil || u == nil || !u.Enabled {
			cancel()
			break
		}
		if u.AuthSource != "ldap" {
			continue
		}
		if s.directory.CheckDirectory(ctx, u) != nil {
			cancel()
			break
		}
		key := s.directory.TrackSession(u, "SIP media", "", "", storage.NewID(), true, func() error { cancel(); return nil })
		tracked = append(tracked, key)
	}
	return func() {
		for _, key := range tracked {
			s.directory.ForgetSession(key)
		}
	}
}
