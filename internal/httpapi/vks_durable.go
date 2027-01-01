// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/meetings"
)

// These requests have no active session and require no room assignment.
// Never forward an arbitrary workspace path to this restricted mux.
func IsClusterMeetingCatalog(r *http.Request) bool {
	if r.URL.EscapedPath() != r.URL.Path {
		return false
	}
	switch r.URL.Path {
	case "/api/v1/me":
		// A deep link loads the existing session profile before joining.
		// Referer is only a routing hint. handleMe still requires a token.
		return clusterMeetingProfile(r)
	case gomonCheckPath:
		return r.Method == http.MethodPost
	case "/api/v1/vks/meetings":
		return r.Method == http.MethodGet || r.Method == http.MethodPost
	case "/api/v1/admin/vks":
		return r.Method == http.MethodGet || r.Method == http.MethodPut
	case gatewayAdminPath:
		return r.Method == "GET" || r.Method == "PUT"
	case gatewaySyncPath:
		return r.Method == "POST"
	case "/api/v1/admin/vks/nodes":
		return r.Method == http.MethodGet
	}
	room, _ := pinCatalogRoom(r)
	return room != "" || IsClusterGuestPreview(r)
}

func (s *Server) meetingCatalog(w http.ResponseWriter, r *http.Request) {
	if !IsClusterMeetingCatalog(r) {
		http.NotFound(w, r)
		return
	}
	switch r.URL.Path {
	case "/api/v1/me":
		s.handleMe(w, r)
	case "/api/v1/vks/meetings", gomonCheckPath:
		s.handleVKS(w, r)
	case "/api/v1/admin/vks":
		s.handleVKSSettings(w, r)
	case "/api/v1/admin/vks/nodes":
		s.handleSFUNodes(w, r)
	case gatewayAdminPath:
		s.handleGatewayAdmin(w, r)
	case gatewaySyncPath:
		s.handleGatewaySync(w, r)
	default:
		if room, _ := pinCatalogRoom(r); room != "" {
			s.handleVKS(w, r)
			return
		}
		if !s.ClusterGuestPreview(w, r) {
			http.NotFound(w, r)
		}
	}
}

// Deliver a session ID, answer or admission only after its transaction commits.
type meetingResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *meetingResponse) Header() http.Header { return b.header }
func (b *meetingResponse) WriteHeader(n int) {
	if b.status == 0 {
		b.status = n
	}
}
func (b *meetingResponse) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	return b.body.Write(p)
}

func (s *Server) durableRooms(db *sql.DB) *meetings.ClusterRooms {
	cfg := s.cfgLive().Cluster
	return s.meetings.ClusterRooms(db, cfg.Timeout, cfg.MeetingExclusiveWebinars, cfg.MeetingTenantSlots, s.ClusterGuestInvites)
}

func (s *Server) MaintainMeetingRooms(ctx context.Context, db *sql.DB, node cluster.Node) {
	rooms := s.durableRooms(db)
	// Detect changes in assignment generation promptly. The stored
	// next_check still controls normal guest and lease maintenance.
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := rooms.Sweep(ctx, node.ID, node.Incarnation); err != nil && ctx.Err() == nil {
			s.log.Warn("cannot sweep meeting leases", "error", err)
		}
	}
}

func (s *Server) DurableMeetingHandler(db *sql.DB) http.Handler {
	rooms := s.durableRooms(db)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		route, ok := cluster.RequestRoute(r.Context())
		if !ok || !route.IsMeeting() {
			writeMeetingError(w, meetings.ErrNotFound)
			return
		}
		if route.Account == cluster.MeetingCatalogKey {
			s.meetingCatalog(w, r)
			return
		}
		tenant, id, ok := strings.Cut(strings.TrimPrefix(route.Account, "meeting:"), ":")
		if !ok || tenant == "" || id == "" {
			writeMeetingError(w, meetings.ErrNotFound)
			return
		}
		claim := meetings.CommandRoute{Tenant: tenant, Room: id, Node: route.NodeID, Incarnation: route.Incarnation, Generation: route.Generation}
		// Don't hold a database lock while reading an untrusted request body.
		if r.Body != nil {
			limit := int64(1024)
			if strings.HasSuffix(r.URL.Path, "/offer") {
				limit = 2 * meetings.MaxOfferSize
			}
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
			if err != nil {
				writeMeetingError(w, meetings.ErrInvalid)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		key := r.Header.Get("Idempotency-Key")
		if len(key) > 128 || len(r.Header.Values("Idempotency-Key")) > 1 {
			writeMeetingError(w, meetings.ErrInvalid)
			return
		}
		result := &meetingResponse{header: make(http.Header)}
		err := rooms.Run(r.Context(), claim, key, func(service *meetings.Service) {
			worker := New(s.cfgLive(), s.log, s.store, s.authn, nil, nil, s.hub)
			worker.SetMeetings(service)
			worker.ClusterMeetingHandler().ServeHTTP(result, r)
		})
		if err != nil {
			switch {
			case errors.Is(err, meetings.ErrLimit), errors.Is(err, meetings.ErrNotFound), errors.Is(err, meetings.ErrConflict):
				writeMeetingError(w, err)
			default:
				if r.Context().Err() == nil {
					s.log.Warn("meeting command did not commit", "error", err)
				}
				writeMeetingError(w, meetings.ErrUnavailable)
			}
			return
		}
		for k, v := range result.header {
			w.Header()[k] = v
		}
		if result.status == 0 {
			result.status = http.StatusOK
		}
		w.WriteHeader(result.status)
		_, _ = w.Write(result.body.Bytes())
	})
}
