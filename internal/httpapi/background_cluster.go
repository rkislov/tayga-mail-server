package httpapi

import (
	"context"
	"errors"

	"github.com/tayga/tms/internal/ha"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

// Bootstrap-only: each backend runs one serial worker per queue. Local delivery
// and source reads must use a Mailstore bound to this exact backend generation.
func (s *Server) SetBackgroundOwner(owner storage.BackgroundOwner, gate ha.WriterGate, local func(context.Context, string) (*mailstore.Store, error)) {
	s.backgroundOwner = &owner
	s.backgroundGate = gate
	s.backgroundMailstore = local
}
func (s *Server) StartBackgroundWorkers(ctx context.Context) {
	s.backgroundOnce.Do(func() {
		go s.runCalendarDeliveries(ctx)
		go s.runTravelJobs(ctx)
		go s.runCalendarHistory(ctx)
	})
}

func (s *Server) jobMailstore(ctx context.Context, user string) (*mailstore.Store, error) {
	if s.backgroundOwner == nil {
		if s.ms == nil {
			return nil, errors.New("mail storage unavailable")
		}
		return s.ms, nil
	}
	if s.backgroundGate == nil || s.backgroundMailstore == nil {
		return nil, storage.ErrJobLease
	}
	if err := s.backgroundGate.AllowWrite(ctx, user); err != nil {
		return nil, err
	}
	return s.backgroundMailstore(ctx, user)
}
func (s *Server) claimCalendarJob(ctx context.Context) (*storage.CalendarDelivery, error) {
	if s.backgroundOwner == nil {
		return s.store.ClaimCalendarDelivery(ctx)
	}
	if s.backgroundGate == nil {
		return nil, storage.ErrJobLease
	}
	rows, err := s.store.PendingCalendarDeliveriesForNode(ctx, *s.backgroundOwner)
	if err != nil {
		return nil, err
	}
	for _, candidate := range rows {
		if candidate.RecipientUserID != "" && s.backgroundGate.AllowWrite(ctx, candidate.RecipientUserID) != nil {
			continue
		}
		job, err := s.store.ClaimCalendarDeliveryByID(ctx, candidate.ID, s.backgroundOwner)
		if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrJobLease) {
			continue
		}
		return job, err
	}
	return nil, storage.ErrNotFound
}
func (s *Server) claimTravelJob(ctx context.Context) (*storage.TravelJob, error) {
	if s.backgroundOwner == nil {
		return s.store.ClaimTravelJob(ctx)
	}
	if s.backgroundGate == nil {
		return nil, storage.ErrJobLease
	}
	rows, err := s.store.PendingTravelJobsForNode(ctx, *s.backgroundOwner)
	if err != nil {
		return nil, err
	}
	for _, candidate := range rows {
		if s.backgroundGate.AllowWrite(ctx, candidate.UserID) != nil {
			continue
		}
		job, err := s.store.ClaimTravelJobByID(ctx, candidate.MessageID, s.backgroundOwner)
		if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrJobLease) {
			continue
		}
		return job, err
	}
	return nil, storage.ErrNotFound
}
