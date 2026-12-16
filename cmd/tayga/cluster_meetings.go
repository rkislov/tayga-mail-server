package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/meetings"
)

func collectMeetingAssignments(ctx context.Context, guard *cluster.HTTPBackend, service *meetings.Service) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := guard.ReleaseIdleMeetings(checkCtx, service.HasRoom)
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Warn("cannot release idle meeting assignments", "error", err)
			}
		}
	}
}

func clusterMeetingResolver(cfg *config.Config, layer *auth.Layer) cluster.MeetingResolver {
	if !cfg.Cluster.MeetingRouting {
		return nil
	}
	api := httpapi.New(cfg, nil, layer.Store, layer, nil, nil, nil)
	return func(r *http.Request) (cluster.MeetingTarget, bool, error) {
		if httpapi.IsClusterMeetingCatalog(r) && !(cfg.Cluster.MailSharding && r.URL.Path == "/api/v1/me") {
			return cluster.MeetingTarget{Catalog: true, Site: cfg.Cluster.MeetingSite}, true, nil
		}
		m, ok, err := api.ClusterMeeting(r)
		if errors.Is(err, httpapi.ErrCalendarGuestSchedule) {
			return cluster.MeetingTarget{}, false, cluster.ErrMeetingGuestSchedule
		}
		if err != nil && !errors.Is(err, auth.ErrInvalidToken) {
			return cluster.MeetingTarget{}, false, cluster.ErrMeetingNotFound
		}
		if !ok || err != nil {
			return cluster.MeetingTarget{}, false, err
		}
		id, err := uuid.Parse(strings.TrimPrefix(m.Room, "tms-"))
		if err != nil {
			return cluster.MeetingTarget{}, false, cluster.ErrMeetingNotFound
		}
		guest := strings.HasPrefix(r.URL.Path, "/api/v1/vks/guest/")
		create := r.Method == http.MethodGet || r.Method == http.MethodPost &&
			(strings.HasSuffix(r.URL.Path, "/join") || r.URL.Path == "/api/v1/vks/join/"+m.Room)
		if guest {
			create = r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/waiting")
		}
		return cluster.MeetingTarget{
			TenantID: m.TenantID, RoomID: id.String(), OwnerID: m.OwnerID, Site: cfg.Cluster.MeetingSite,
			Create: create, Resume: !create,
		}, true, nil
	}
}
