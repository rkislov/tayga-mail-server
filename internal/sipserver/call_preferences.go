package sipserver

import (
	"context"
	"errors"
	"time"

	"github.com/emiago/sipgo/sip"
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
		next, err := s.forwardingTarget(ctx, current.TenantID, id)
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

const conditionalRingTimeout = 20 * time.Second

func (s *Server) forwardingTarget(ctx context.Context, tenantID, userID string) (*storage.SIPExtension, error) {
	target, err := s.store.GetSIPExtension(ctx, userID)
	if err != nil {
		return nil, err
	}
	if target.TenantID != tenantID {
		return nil, storage.ErrNotFound
	}
	if err := s.extensionAllowed(ctx, target); err != nil {
		return nil, err
	}
	return target, nil
}

func (s *Server) conditionalDestination(ctx context.Context, tx sip.ServerTransaction, line *storage.SIPExtension, condition storage.SIPForwardCondition, visited map[string]bool) *storage.SIPExtension {
	if line == nil {
		return nil
	}
	destination := line.ForwardTarget(condition)
	if destination == "" {
		return nil
	}
	if visited[destination] || len(visited) > storage.MaxSIPForwardHops {
		traceProblem(tx, "forward_loop")
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	target, err := s.forwardingTarget(ctx, line.TenantID, destination)
	if err == nil {
		target, err = s.followForwarding(ctx, target)
	}
	if err != nil {
		if errors.Is(err, storage.ErrSIPForwardLoop) {
			traceProblem(tx, "forward_loop")
		}
		return nil
	}
	if visited[target.UserID] {
		traceProblem(tx, "forward_loop")
		return nil
	}
	route := "call_forward_no_answer"
	if condition == storage.SIPForwardBusy {
		route = "call_forward_busy"
	}
	traceRoute(tx, route, target.Number, "")
	return target
}

func (v *voiceSession) changeCallPreference(caller *storage.SIPExtension, pack voiceNotifications, action string) {
	reply := action + "_ok"
	condition := storage.SIPForwardAlways
	switch action {
	case "forward_busy_enable", "forward_busy_disable":
		condition = storage.SIPForwardBusy
	case "forward_no_answer_enable", "forward_no_answer_disable":
		condition = storage.SIPForwardNoAnswer
	}
	var err error
	switch action {
	case "forward_enable", "forward_busy_enable", "forward_no_answer_enable":
		reply = "forward_enable_ok"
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
			err = v.s.store.SetSIPCallForward(ctx, caller, condition, target.UserID)
		}
		cancel()
		if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrSIPForwardLoop) {
			v.play(v.ctx, v.serviceSpeech(pack, "forward_invalid"))
			return
		}
	case "forward_disable", "forward_busy_disable", "forward_no_answer_disable":
		reply = "forward_disable_ok"
		ctx, cancel := context.WithTimeout(v.ctx, 3*time.Second)
		err = v.s.store.SetSIPCallForward(ctx, caller, condition, "")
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
