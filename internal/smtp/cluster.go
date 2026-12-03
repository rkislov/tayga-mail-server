package smtp

import (
	"context"
	"errors"
	"github.com/tayga/tms/internal/storage"
	"time"
)

// ClusterDelivery is accepted only from certificate-pinned backend peers.
type ClusterDelivery struct {
	Recipient string `json:"recipient"`
	SenderID  string `json:"sender_id,omitempty"`
	From      string `json:"from"`
	Peer      string `json:"peer"`
	Helo      string `json:"helo"`
	MessageID string `json:"message_id"`
	Data      []byte `json:"data"`
}
type DeliveryRouter func(context.Context, *storage.User, ClusterDelivery) (bool, error)
type SubmissionRouter func(context.Context, *storage.User, []string, []byte) error

type RateLimitCheck func(context.Context, string, string, int, time.Duration) (bool, error)

// SetRateLimitCheck installs shared counters before Start. Standalone servers
// retain their existing in-process counters.
func (s *Server) SetRateLimitCheck(check RateLimitCheck) { s.rateLimitCheck = check }

func (s *Server) SetDeliveryRouter(router DeliveryRouter)     { s.deliveryRouter = router }
func (s *Server) SetSubmissionRouter(router SubmissionRouter) { s.submissionRouter = router }
func (s *Server) DeliverCluster(ctx context.Context, in ClusterDelivery) error {
	if s.submission == nil {
		return errors.New("mail delivery unavailable")
	}
	var user *storage.User
	if in.SenderID != "" {
		var err error
		user, err = s.store.GetUserByID(ctx, in.SenderID)
		if err != nil || !user.Enabled {
			return errors.New("sender unavailable")
		}
	}
	sess := &session{backend: s.submission, user: user, from: in.From, remote: in.Peer, helo: in.Helo}
	return sess.deliver(ctx, in.Recipient, in.Data, in.MessageID)
}
