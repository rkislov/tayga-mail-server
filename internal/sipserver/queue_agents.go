package sipserver

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
)

type QueueParticipation struct {
	Extension string `json:"extension"`
	storage.SIPQueueMembership
}

type QueueAction string

const (
	QueueJoin   QueueAction = "join"
	QueueLeave  QueueAction = "leave"
	QueuePause  QueueAction = "pause"
	QueueResume QueueAction = "resume"
)

type QueueServiceCode struct {
	Prefix string      `json:"prefix"`
	Action QueueAction `json:"action"`
}

var queueServiceCodes = []QueueServiceCode{
	{Prefix: "*81", Action: QueueJoin},
	{Prefix: "*82", Action: QueueLeave},
	{Prefix: "*83", Action: QueuePause},
	{Prefix: "*84", Action: QueueResume},
}

func matchQueueServiceCode(number string) (QueueServiceCode, string, bool) {
	for _, code := range queueServiceCodes {
		if extension, found := strings.CutPrefix(number, code.Prefix); found {
			return code, extension, true
		}
	}
	return QueueServiceCode{}, "", false
}

var ErrQueueNotJoined = errors.New("join the queue before changing its pause state")

type queueKey struct {
	tenantID, extension string
}

type queueOfferKey struct {
	queueKey
	userID string
}

type queueOffer struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (s *Server) assignedQueue(agent *storage.SIPExtension, extension string) *VoiceQueue {
	if voice := s.routing.active.Load().voice[agent.TenantID]; voice != nil {
		if q := voice.queues[extension]; q != nil && slices.Contains(q.Agents, agent.Number) {
			return q
		}
	}
	return nil
}

func (s *Server) QueueParticipation(ctx context.Context, user *storage.User) ([]QueueParticipation, error) {
	result := []QueueParticipation{}
	voice := s.routing.active.Load().voice[user.TenantID]
	if voice == nil || len(voice.queues) == 0 {
		return result, nil
	}
	agent, err := s.store.GetSIPExtension(ctx, user.ID)
	if errors.Is(err, storage.ErrNotFound) || (err == nil && agent.TenantID != user.TenantID) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	memberships, err := s.store.SIPQueueMemberships(ctx, user.TenantID, user.ID)
	if err != nil {
		return nil, err
	}
	for extension, queue := range voice.queues {
		if !slices.Contains(queue.Agents, agent.Number) {
			continue
		}
		result = append(result, QueueParticipation{Extension: extension, SIPQueueMembership: queueMembership(queue, memberships)})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Extension < result[j].Extension })
	return result, nil
}

func queueMembership(queue *VoiceQueue, memberships map[string]storage.SIPQueueMembership) storage.SIPQueueMembership {
	if state, saved := memberships[queue.Extension]; saved {
		return state
	}
	return storage.SIPQueueMembership{Joined: !queue.RequireJoin}
}

func (s *Server) ChangeQueueParticipation(ctx context.Context, user *storage.User, extension string, action QueueAction) (QueueParticipation, error) {
	agent, err := s.store.GetSIPExtension(ctx, user.ID)
	if err != nil {
		return QueueParticipation{}, err
	}
	if agent.TenantID != user.TenantID {
		return QueueParticipation{}, storage.ErrNotFound
	}
	return s.changeQueueParticipation(ctx, agent, extension, action)
}

func (s *Server) changeQueueParticipation(ctx context.Context, agent *storage.SIPExtension, extension string, action QueueAction) (QueueParticipation, error) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	queue := s.assignedQueue(agent, extension)
	if queue == nil {
		return QueueParticipation{}, storage.ErrNotFound
	}
	key := queueOfferKey{queueKey{agent.TenantID, extension}, agent.UserID}
	state, err := s.store.SIPQueueMembership(ctx, key.tenantID, key.userID, key.extension, !queue.RequireJoin)
	if err != nil {
		return QueueParticipation{}, err
	}
	switch action {
	case QueueJoin:
		state.Joined = true
	case QueueLeave:
		state = storage.SIPQueueMembership{}
	case QueuePause, QueueResume:
		if !state.Joined {
			return QueueParticipation{}, ErrQueueNotJoined
		}
		state.Paused = action == QueuePause
	default:
		return QueueParticipation{}, errors.New("invalid queue action")
	}
	if err := s.store.SetSIPQueueMembership(ctx, key.tenantID, key.userID, key.extension, state); err != nil {
		return QueueParticipation{}, err
	}
	if offer := s.queueOffers[key]; (!state.Joined || state.Paused) && offer != nil {
		offer.cancel()
		delete(s.queueOffers, key)
	}
	return QueueParticipation{Extension: extension, SIPQueueMembership: state}, nil
}

func (s *Server) beginQueueOffer(ctx context.Context, key queueOfferKey, agent *storage.SIPExtension) *queueOffer {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	queue := s.assignedQueue(agent, key.extension)
	if queue == nil || ctx.Err() != nil {
		return nil
	}
	state, err := s.store.SIPQueueMembership(ctx, key.tenantID, key.userID, key.extension, !queue.RequireJoin)
	if err != nil || !state.Joined || state.Paused || ctx.Err() != nil {
		return nil
	}
	wrapping, err := s.store.SIPWrapupActive(ctx, key.tenantID, key.userID, time.Now().UnixMilli())
	if err != nil || wrapping || ctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	offer := &queueOffer{ctx: ctx, cancel: cancel}
	s.queueOffers[key] = offer
	return offer
}

// Removing the offer commits the agent's answer against a concurrent pause or leave.
func (s *Server) finishQueueOffer(key queueOfferKey, offer *queueOffer) bool {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	if s.queueOffers[key] == offer {
		delete(s.queueOffers, key)
	}
	active := offer.ctx.Err() == nil
	offer.cancel()
	return active
}

func (s *Server) queueCode(req *sip.Request, tx sip.ServerTransaction, agent *storage.SIPExtension) bool {
	code := req.Recipient.User
	command, extension, found := matchQueueServiceCode(code)
	if !found {
		return false
	}
	action := command.Action
	traceRoute(tx, "queue_code", extension, "")
	if !validExtension(extension) || s.assignedQueue(agent, extension) == nil {
		respond(req, tx, 404, "Queue Not Found")
		return true
	}
	v, err := s.voiceAnswer(req, tx, nil, nil, nil)
	if err != nil {
		respond(req, tx, 488, "G.711 Voice Service Unavailable")
		return true
	}
	defer v.relay.close()
	defer v.finish()
	defer s.trackDirectoryUsers(v.cancel, agent.UserID)()
	ctx, cancel := context.WithTimeout(v.ctx, 3*time.Second)
	defer cancel()
	if _, err := s.changeQueueParticipation(ctx, agent, extension, action); err != nil {
		if !errors.Is(err, ErrQueueNotJoined) {
			s.log.Warn("cannot change SIP queue participation", "error", err)
		}
		v.play(v.ctx, tone(425, 700))
	} else if action == QueueJoin || action == QueueResume {
		v.play(v.ctx, tone(950, 300))
	} else {
		v.play(v.ctx, tone(650, 300))
	}
	return true
}
