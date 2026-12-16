package cluster

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
)

var (
	ErrMeetingNotFound      = errors.New("cluster: meeting not found")
	ErrMeetingGuestSchedule = errors.New("cluster: outside guest interval")
	errRouteAuth            = errors.New("cluster: authentication required")
)

func resolveTarget(r *http.Request, account AccountResolver, meeting MeetingResolver) (string, *MeetingTarget, error) {
	if meeting != nil {
		m, ok, err := meeting(r)
		if err != nil {
			if errors.Is(err, ErrMeetingNotFound) || errors.Is(err, ErrMeetingGuestSchedule) {
				return "", nil, err
			}
			return "", nil, errRouteAuth
		}
		if ok {
			if !m.valid() {
				return "", nil, ErrMeetingNotFound
			}
			return m.Key(), &m, nil
		}
	}
	key, err := account(r)
	if err != nil || key == "" || strings.HasPrefix(key, meetingPrefix) {
		return "", nil, errRouteAuth
	}
	return key, nil, nil
}

func writeRouteError(w http.ResponseWriter, err error) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case errors.Is(err, ErrMeetingGuestSchedule):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"meeting_guest_schedule"}`))
	case errors.Is(err, errRouteAuth):
		http.Error(w, "authentication required", http.StatusUnauthorized)
	case errors.Is(err, ErrMeetingNotFound), errors.Is(err, ErrStale):
		http.Error(w, "meeting not found", http.StatusNotFound)
	case errors.Is(err, ErrMeetingLimit):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"meeting_limit"}`))
	default:
		http.Error(w, "backend unavailable", http.StatusServiceUnavailable)
	}
}

// Requests pin their local assignment BEFORE checking its generation. The
// collector never releases a room while a checked request could still start
// it. A negative count is a brief per-room release barrier, not a global lock.
type meetingRequests struct {
	mu     sync.Mutex
	active map[string]int
}

func (g *meetingRequests) start(key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active[key] < 0 {
		return false
	}
	if g.active == nil {
		g.active = make(map[string]int)
	}
	g.active[key]++
	return true
}
func (g *meetingRequests) finish(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active[key] <= 1 {
		delete(g.active, key)
	} else {
		g.active[key]--
	}
}
func (g *meetingRequests) releasing(key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active[key] != 0 {
		return false
	}
	if g.active == nil {
		g.active = make(map[string]int)
	}
	g.active[key] = -1
	return true
}

// ReleaseIdleMeetings is called only by this boot's backend after its service
// reaps a room. Also reclaim placements that never reached the backend. Age
// alone is never a reason to release an assignment. Keep the generation for
// reopening a permanent link (even on the same node).
func (b *HTTPBackend) ReleaseIdleMeetings(ctx context.Context, exists func(tenant, room string) bool) error {
	if b.Meeting == nil || b.Directory == nil || b.Directory.DB == nil || exists == nil {
		return ErrUnavailable
	}
	db := b.Directory.DB
	rows, err := db.QueryContext(ctx, `SELECT tenant_id,room_id,generation FROM dynamic_cluster_meetings m
 WHERE node_id=$1 AND incarnation=$2 AND NOT released AND assigned_at < clock_timestamp()-interval '1 minute'
 AND NOT EXISTS (SELECT 1 FROM dynamic_cluster_meeting_state s WHERE s.tenant_id=m.tenant_id AND s.room_id=m.room_id AND s.snapshot IS NOT NULL)`, b.Node.ID, b.Node.Incarnation)
	if err != nil {
		return err
	}
	defer rows.Close()
	type candidate struct {
		MeetingTarget
		generation int64
	}
	var pending []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.TenantID, &c.RoomID, &c.generation); err != nil {
			return err
		}
		if !exists(c.TenantID, c.RoomID) {
			pending = append(pending, c)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range pending {
		key := c.Key()
		if !b.inFlight.releasing(key) {
			continue
		}
		if !exists(c.TenantID, c.RoomID) {
			_, err = db.ExecContext(ctx, `UPDATE dynamic_cluster_meetings m SET released=true
 WHERE tenant_id=$1 AND room_id=$2 AND node_id=$3 AND incarnation=$4 AND generation=$5 AND NOT released
 AND NOT EXISTS (SELECT 1 FROM dynamic_cluster_meeting_state s WHERE s.tenant_id=m.tenant_id AND s.room_id=m.room_id AND s.snapshot IS NOT NULL)
 AND EXISTS (SELECT 1 FROM dynamic_cluster_nodes n WHERE n.node_id=m.node_id AND n.incarnation=m.incarnation
             AND n.state IN ('ready','draining') AND n.heartbeat>clock_timestamp()-$6::interval)`,
				c.TenantID, c.RoomID, b.Node.ID, b.Node.Incarnation, c.generation, b.Directory.timeout().String())
		}
		b.inFlight.finish(key)
		if err != nil {
			return err
		}
	}
	return nil
}
