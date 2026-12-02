package meetings

import (
	"context"
	"sync"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

type NodeStatus struct {
	URL                string               `json:"url"`
	ConfiguredCapacity int                  `json:"configured_capacity"`
	Health             *meetingmedia.Health `json:"health"`
}

func (s *Service) NodeStatuses(ctx context.Context) []NodeStatus {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	statuses := make([]NodeStatus, len(s.nodes))
	var probes sync.WaitGroup
	for i, node := range s.nodes {
		statuses[i] = NodeStatus{URL: node.client.Origin, ConfiguredCapacity: node.capacity}
		probes.Go(func() {
			health, err := node.client.Health(ctx)
			if err == nil {
				statuses[i].Health = &health
			}
		})
	}
	probes.Wait()
	return statuses
}
