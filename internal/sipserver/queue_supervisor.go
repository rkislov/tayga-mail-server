package sipserver

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/tayga/tms/internal/storage"
)

type SupervisorQueue struct {
	Extension       string            `json:"extension"`
	Waiting         int               `json:"waiting"`
	CallbackWaiting int               `json:"callback_waiting,omitempty"`
	Agents          []SupervisorAgent `json:"agents"`
}

type SupervisorAgent struct {
	QueueParticipation
	Name        string `json:"name"`
	Provisioned bool   `json:"provisioned"`
	Talking     bool   `json:"talking"`
	Ringing     bool   `json:"ringing"`
	WrappingUp  bool   `json:"wrapping_up"`
}

func (s *Server) QueueOverview(ctx context.Context, tenantID string) ([]SupervisorQueue, error) {
	result := []SupervisorQueue{}
	voice := s.routing.active.Load().voice[tenantID]
	if voice == nil || len(voice.queues) == 0 {
		return result, nil
	}
	agents, err := s.store.SIPQueueAgents(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	wrapping, err := s.store.ActiveSIPWrapups(ctx, tenantID, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	s.queueMu.Lock()
	for extension, queue := range voice.queues {
		key := queueKey{tenantID, extension}
		entry := SupervisorQueue{Extension: extension, Agents: make([]SupervisorAgent, 0, len(queue.Agents))}
		for _, id := range s.queueWaiting[key] {
			if s.callbacks[id] == nil {
				entry.Waiting++
			} else {
				entry.CallbackWaiting++
			}
		}
		// Scheduled retries are pending but deliberately not in the live queue.
		for _, job := range s.callbacks {
			if job.key() == key && !job.running && job.NextMS > 0 && !slices.Contains(s.queueWaiting[key], job.ID) {
				entry.CallbackWaiting++
			}
		}
		for _, number := range queue.Agents {
			agent, provisioned := agents[number]
			var state storage.SIPQueueMembership
			if provisioned {
				state = queueMembership(queue, agent.Memberships)
			}
			entry.Agents = append(entry.Agents, SupervisorAgent{
				QueueParticipation: QueueParticipation{Extension: number, SIPQueueMembership: state},
				Name:               agent.Name, Provisioned: provisioned, Talking: s.talking[agent.UserID] > 0,
				Ringing: s.queueOffers[queueOfferKey{key, agent.UserID}] != nil, WrappingUp: wrapping[agent.UserID],
			})
		}
		result = append(result, entry)
	}
	s.queueMu.Unlock()
	sort.Slice(result, func(i, j int) bool { return result[i].Extension < result[j].Extension })
	return result, nil
}

func (s *Server) removeWaitingCall(key queueKey, callID string) {
	waiting := slices.DeleteFunc(s.queueWaiting[key], func(id string) bool { return id == callID })
	if len(waiting) == 0 {
		delete(s.queueWaiting, key)
	} else {
		s.queueWaiting[key] = waiting
	}
}

func (s *Server) startConversation(record *storage.SIPCall, queue *VoiceQueue) func() {
	users := [2]string{record.CallerID, record.CalleeID}
	numbers := [2]string{record.CallerExtension, record.CalleeExtension}
	s.queueMu.Lock()
	if queue != nil {
		s.removeWaitingCall(queueKey{record.TenantID, queue.Extension}, record.ID)
	}
	for _, id := range users {
		if id != "" {
			s.talking[id]++
		}
	}
	s.queueMu.Unlock()
	return func() {
		s.queueMu.Lock()
		defer s.queueMu.Unlock()
		now := time.Now()
		for i, id := range users {
			if id == "" {
				continue
			}
			if s.talking[id] <= 1 {
				delete(s.talking, id)
				s.lastCallEnd[queueKey{record.TenantID, numbers[i]}] = now
			} else {
				s.talking[id]--
			}
		}
	}
}

func (s *Server) queueOrder(tenantID string, q *VoiceQueue) []string {
	if q.Strategy != "longest_idle" {
		return q.Agents
	}
	ordered := slices.Clone(q.Agents)
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	slices.SortStableFunc(ordered, func(a, b string) int {
		return s.lastCallEnd[queueKey{tenantID, a}].Compare(s.lastCallEnd[queueKey{tenantID, b}])
	})
	return ordered
}
