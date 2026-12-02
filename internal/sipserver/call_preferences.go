package sipserver

import (
	"context"
	"errors"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func (s *Server) followForwarding(ctx context.Context, current *storage.SIPExtension) (*storage.SIPExtension, error) {
	if current.ForwardUserID == "" {
		return current, nil
	}
	visited := map[string]bool{current.UserID: true}
	for current.ForwardUserID != "" {
		id := current.ForwardUserID
		if visited[id] || len(visited) > storage.MaxSIPForwardHops {
			return nil, storage.ErrSIPForwardLoop
		}
		next, err := s.store.GetSIPExtension(ctx, id)
		if err == nil {
			if next.TenantID != current.TenantID {
				err = storage.ErrNotFound
			} else {
				err = s.extensionAllowed(ctx, next)
			}
		}
		if errors.Is(err, storage.ErrNotFound) {
			// A destination that is no longer available leaves the call at the current line.
			return current, nil
		}
		if err != nil {
			return nil, err
		}
		visited[id] = true
		current = next
	}
	return current, nil
}

func (v *voiceSession) changeCallPreference(caller *storage.SIPExtension, pack voiceNotifications, action string) {
	reply := action + "_ok"
	var err error
	switch action {
	case "forward_enable":
		number := v.readIVRNumber(v.serviceSpeech(pack, "forward_prompt"), nil, 5*time.Second)
		if v.ctx.Err() != nil {
			return
		}
		if !validExtension(number) {
			v.play(v.ctx, v.serviceSpeech(pack, "forward_invalid"))
			return
		}
		ctx, cancel := context.WithTimeout(v.ctx, 3*time.Second)
		target, lookupErr := v.s.findExtension(ctx, caller.TenantID, number)
		err = lookupErr
		if err == nil {
			err = v.s.store.SetSIPCallForward(ctx, caller, target.UserID)
		}
		cancel()
		if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrSIPForwardLoop) {
			v.play(v.ctx, v.serviceSpeech(pack, "forward_invalid"))
			return
		}
	case "forward_disable":
		ctx, cancel := context.WithTimeout(v.ctx, 3*time.Second)
		err = v.s.store.SetSIPCallForward(ctx, caller, "")
		cancel()
	case "dnd_enable", "dnd_disable":
		ctx, cancel := context.WithTimeout(v.ctx, 3*time.Second)
		err = v.s.store.SetSIPDoNotDisturb(ctx, caller, action == "dnd_enable")
		cancel()
	}
	if err != nil {
		v.s.log.Warn("cannot change SIP call preference", "action", action, "error", err)
		reply = "call_preference_failed"
	}
	v.play(v.ctx, v.serviceSpeech(pack, reply))
}
