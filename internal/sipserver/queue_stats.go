package sipserver

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
)

var (
	errQueueOfferTimeout = errors.New("queue agent did not answer in time")
	errQueueWaitTimeout  = errors.New("caller reached the queue wait limit")
)

type queueVisit struct {
	queue   *VoiceQueue
	entered time.Time
	call    storage.SIPQueueCall
	agents  map[string]storage.SIPQueueCallAgent
}

func missedQueueOffer(offer, setup context.Context, ringing bool, err error) bool {
	if err == nil {
		return false
	}
	cause := context.Cause(setup)
	if errors.Is(cause, errQueueOfferTimeout) || (ringing && errors.Is(cause, errQueueWaitTimeout)) {
		return true
	}
	var response *sipgo.ErrDialogResponse
	if offer.Err() != nil || !errors.As(err, &response) {
		return false
	}
	switch response.Res.StatusCode {
	case sip.StatusRequestTimeout, sip.StatusTemporarilyUnavailable, sip.StatusBusyHere,
		sip.StatusGlobalBusyEverywhere, sip.StatusGlobalDecline:
		return true
	}
	return false
}

func (s *Server) QueueStats(ctx context.Context, tenantID string, from, to time.Time) (storage.SIPQueueStats, error) {
	stats, err := s.store.SIPQueueStats(ctx, tenantID, from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return storage.SIPQueueStats{}, err
	}
	voice := s.routing.active.Load().voice[tenantID]
	if voice != nil && len(voice.queues) > 0 {
		agents, err := s.store.SIPQueueAgents(ctx, tenantID)
		if err != nil {
			return storage.SIPQueueStats{}, err
		}
		seenQueues, seenAgents := make(map[string]bool), make(map[string]bool)
		for _, row := range stats.Queues {
			seenQueues[row.Extension] = true
		}
		for _, row := range stats.Agents {
			seenAgents[row.UserID] = true
		}
		for extension, queue := range voice.queues {
			if !seenQueues[extension] {
				stats.Queues = append(stats.Queues, storage.SIPQueueStatsRow{Extension: extension})
			}
			for _, number := range queue.Agents {
				if agent, found := agents[number]; found && !seenAgents[agent.UserID] {
					seenAgents[agent.UserID] = true
					stats.Agents = append(stats.Agents, storage.SIPQueueStatsRow{Extension: number, UserID: agent.UserID, Name: agent.Name})
				}
			}
		}
	}
	slices.SortFunc(stats.Queues, func(a, b storage.SIPQueueStatsRow) int { return strings.Compare(a.Extension, b.Extension) })
	slices.SortFunc(stats.Agents, func(a, b storage.SIPQueueStatsRow) int {
		if a.Extension != b.Extension {
			return strings.Compare(a.Extension, b.Extension)
		}
		return strings.Compare(a.UserID, b.UserID)
	})
	return stats, nil
}
