package cluster

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

// Coordinators opt in per process boot. Their assignments deliberately never
// appear in mailbox balancing, ingress, or the account recovery worker.
const meetingSchema = `
CREATE TABLE IF NOT EXISTS dynamic_cluster_meeting_creates (
 request_hash BYTEA PRIMARY KEY, payload_hash BYTEA NOT NULL, room_name TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS dynamic_cluster_coordinators (
 node_id TEXT PRIMARY KEY REFERENCES dynamic_cluster_nodes(node_id),
 incarnation TEXT NOT NULL, site TEXT NOT NULL, room_limit INTEGER NOT NULL CHECK(room_limit BETWEEN 1 AND 1024)
);
CREATE TABLE IF NOT EXISTS dynamic_cluster_meetings (
 tenant_id TEXT NOT NULL, room_id TEXT NOT NULL, owner_id TEXT NOT NULL,
 node_id TEXT NOT NULL REFERENCES dynamic_cluster_nodes(node_id), incarnation TEXT NOT NULL,
 generation BIGINT NOT NULL CHECK(generation>0), assigned_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 released BOOLEAN NOT NULL DEFAULT false, PRIMARY KEY (tenant_id,room_id)
);
CREATE INDEX IF NOT EXISTS dynamic_cluster_meetings_node ON dynamic_cluster_meetings(node_id,incarnation) WHERE NOT released;
CREATE INDEX IF NOT EXISTS dynamic_cluster_meetings_owner ON dynamic_cluster_meetings(tenant_id,owner_id) WHERE NOT released;`

const meetingPrefix = "meeting:"

func (r Route) IsMeeting() bool { return strings.HasPrefix(r.Account, meetingPrefix) }

var siteName = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

// A resolver derives all three IDs from the authorized server-side meeting.
// Only read-room or join can open a room. Late session traffic cannot create one.
type MeetingTarget struct {
	TenantID, RoomID, OwnerID, Site string
	Create                          bool
	Resume                          bool // may reclaim an existing snapshot, never create a new room
	Catalog                         bool // stateless metadata operations on any ready coordinator
}

type MeetingResolver func(*http.Request) (MeetingTarget, bool, error)

const MeetingCatalogKey = meetingPrefix + "catalog"

func (m MeetingTarget) Key() string {
	if m.Catalog {
		return MeetingCatalogKey
	}
	return meetingPrefix + m.TenantID + ":" + m.RoomID
}

func (m MeetingTarget) valid() bool {
	if m.Catalog {
		return m.TenantID == "" && m.RoomID == "" && m.OwnerID == "" && !m.Create && !m.Resume
	}
	id, err := uuid.Parse(m.RoomID)
	return err == nil && id.String() == m.RoomID && validMeetingID(m.TenantID) && validMeetingID(m.OwnerID) && (m.Site == "" || siteName.MatchString(m.Site))
}

func validMeetingID(s string) bool {
	return s != "" && len(s) <= 128 && strings.TrimSpace(s) == s && !strings.ContainsAny(s, ":\r\n\x00")
}

// Coordinator is a read-only view of the current participant in the pool.
// Rooms counts assigned rooms, not media streams or active users.
type Coordinator struct {
	NodeID      string `json:"node_id"`
	Incarnation string `json:"incarnation"`
	Site        string `json:"site"`
	State       string `json:"state"`
	Live        bool   `json:"live"`
	Capacity    int    `json:"capacity"`
	Rooms       int    `json:"rooms"`
	Pending     int    `json:"pending_handover"`
}

func (d *Directory) Coordinators(ctx context.Context) ([]Coordinator, error) {
	if d == nil || d.DB == nil {
		return nil, ErrUnavailable
	}
	rows, err := d.DB.QueryContext(ctx, `
 SELECT n.node_id,n.incarnation,c.site,n.state,n.state<>'fenced' AND n.heartbeat>clock_timestamp()-$1::interval,
        c.room_limit,count(m.room_id),count(*) FILTER(WHERE s.generation < m.generation)
 FROM dynamic_cluster_nodes n JOIN dynamic_cluster_coordinators c USING(node_id,incarnation)
 LEFT JOIN dynamic_cluster_meetings m ON m.node_id=n.node_id AND m.incarnation=n.incarnation AND NOT m.released
 LEFT JOIN dynamic_cluster_meeting_state s ON s.tenant_id=m.tenant_id AND s.room_id=m.room_id
 GROUP BY n.node_id,c.node_id ORDER BY n.node_id`, d.timeout().String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Coordinator{}
	for rows.Next() {
		var c Coordinator
		if err = rows.Scan(&c.NodeID, &c.Incarnation, &c.Site, &c.State, &c.Live, &c.Capacity, &c.Rooms, &c.Pending); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RegisterCoordinator is called after backend registration and before Activate.
// Re-registration is idempotent and can never change a running boot's capacity.
func (d *Directory) RegisterCoordinator(ctx context.Context, n Node, site string, rooms int) error {
	if !siteName.MatchString(site) || rooms < 1 || rooms > 1024 {
		return errors.New("cluster: invalid meeting site or room limit")
	}
	tx, err := d.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state string
	err = tx.QueryRowContext(ctx, `SELECT state FROM dynamic_cluster_nodes WHERE node_id=$1 AND incarnation=$2 AND endpoint=$3`, n.ID, n.Incarnation, n.URL).Scan(&state)
	if err == sql.ErrNoRows || state == "fenced" {
		return ErrStale
	}
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO dynamic_cluster_coordinators AS c(node_id,incarnation,site,room_limit) VALUES($1,$2,$3,$4)
 ON CONFLICT(node_id) DO UPDATE SET incarnation=EXCLUDED.incarnation,site=EXCLUDED.site,room_limit=EXCLUDED.room_limit
 WHERE c.incarnation<>EXCLUDED.incarnation OR (c.site=EXCLUDED.site AND c.room_limit=EXCLUDED.room_limit)`, n.ID, n.Incarnation, site, rooms)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrConflict
	}
	return tx.Commit()
}

type meetingQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Lookup never changes ownership. A silent or restarted coordinator is not
// sufficient reason to permit a second writer, even after its heartbeat expires.
func (d *Directory) lookupMeeting(ctx context.Context, q meetingQuery, m MeetingTarget) (Route, error) {
	r := Route{Account: m.Key()}
	var owner string
	var live, released, fenced, ended bool
	err := q.QueryRowContext(ctx, `
 SELECT m.node_id,m.incarnation,m.generation,n.endpoint,m.owner_id,m.released,
   (n.incarnation=m.incarnation AND n.state IN ('ready','draining') AND n.heartbeat>clock_timestamp()-$3::interval
    AND EXISTS (SELECT 1 FROM dynamic_cluster_coordinators c WHERE c.node_id=m.node_id AND c.incarnation=m.incarnation)),
   EXISTS(SELECT 1 FROM dynamic_cluster_fences f WHERE f.node_id=m.node_id AND f.incarnation=m.incarnation),
   EXISTS(SELECT 1 FROM dynamic_cluster_meeting_state s WHERE s.tenant_id=m.tenant_id AND s.room_id=m.room_id
           AND s.snapshot IS NULL AND s.expires_at>clock_timestamp())
 FROM dynamic_cluster_meetings m JOIN dynamic_cluster_nodes n ON n.node_id=m.node_id
 WHERE m.tenant_id=$1 AND m.room_id=$2`, m.TenantID, m.RoomID, d.timeout().String()).Scan(&r.NodeID, &r.Incarnation, &r.Generation, &r.URL, &owner, &released, &live, &fenced, &ended)
	if err != nil {
		return r, err
	}
	if ended {
		return r, ErrStale
	}
	if released || fenced {
		return r, sql.ErrNoRows
	}
	if owner != m.OwnerID {
		return r, ErrConflict
	}
	if !live {
		return r, ErrUnavailable
	}
	return r, nil
}

// ResolveMeeting reuses a current route without taking the placement lock.
// For new owners the same transaction lock as registration/draining/fencing
// serializes both the capacity decision and the actual claim.
func (d *Directory) ResolveMeeting(ctx context.Context, m MeetingTarget) (Route, error) {
	if d == nil || d.DB == nil {
		return Route{}, ErrUnavailable
	}
	if !m.valid() {
		return Route{}, ErrNotOwner
	}
	if m.Catalog {
		r := Route{Account: MeetingCatalogKey, Generation: 1}
		err := d.DB.QueryRowContext(ctx, `SELECT n.node_id,n.incarnation,n.endpoint
 FROM dynamic_cluster_nodes n JOIN dynamic_cluster_coordinators c USING(node_id,incarnation)
 WHERE n.state='ready' AND n.heartbeat>clock_timestamp()-$1::interval
 ORDER BY (c.site=$2) DESC,n.node_id LIMIT 1`, d.timeout().String(), m.Site).Scan(&r.NodeID, &r.Incarnation, &r.URL)
		if err == sql.ErrNoRows {
			return Route{}, ErrUnavailable
		}
		return r, err
	}
	r, err := d.lookupMeeting(ctx, d.DB, m)
	if err != sql.ErrNoRows {
		return r, err
	}
	if !m.Create && !m.Resume {
		return Route{}, ErrStale
	}
	tx, err := d.begin(ctx)
	if err != nil {
		return Route{}, err
	}
	defer tx.Rollback()
	r, err = d.lookupMeeting(ctx, tx, m)
	if err == nil {
		return r, tx.Commit()
	}
	if err != sql.ErrNoRows {
		return Route{}, err
	}

	if !m.Create {
		var ok bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dynamic_cluster_meetings m
 JOIN dynamic_cluster_meeting_state s USING (tenant_id,room_id)
 JOIN dynamic_cluster_fences f ON f.node_id=m.node_id AND f.incarnation=m.incarnation
 WHERE m.tenant_id=$1 AND m.room_id=$2 AND m.owner_id=$3 AND NOT m.released
 AND s.snapshot IS NOT NULL AND s.expires_at>clock_timestamp())`, m.TenantID, m.RoomID, m.OwnerID).Scan(&ok)
		if err != nil {
			return Route{}, err
		}
		if !ok {
			return Route{}, ErrStale
		}
	}

	// Match the service's per-organizer limit across all coordinators. A
	// confirmed fenced boot cannot still hold live organizer slots.
	var own int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM dynamic_cluster_meetings m
 WHERE m.tenant_id=$1 AND m.owner_id=$2 AND NOT m.released
 AND NOT EXISTS (SELECT 1 FROM dynamic_cluster_fences f WHERE f.node_id=m.node_id AND f.incarnation=m.incarnation)`, m.TenantID, m.OwnerID).Scan(&own)
	if err != nil {
		return Route{}, err
	}
	if own >= 4 {
		return Route{}, ErrMeetingLimit
	}

	// Capacity is a hard limit. Prefer the frontend's site at equal load,
	// and never overrun the service's per-tenant limit on a single process.
	err = tx.QueryRowContext(ctx, `
 SELECT n.node_id,n.incarnation,n.endpoint
 FROM dynamic_cluster_nodes n JOIN dynamic_cluster_coordinators c USING(node_id,incarnation)
 LEFT JOIN dynamic_cluster_meetings m ON m.node_id=n.node_id AND m.incarnation=n.incarnation AND NOT m.released
 WHERE n.state='ready' AND n.heartbeat>clock_timestamp()-$1::interval
 GROUP BY n.node_id,c.node_id
 HAVING count(m.room_id)<c.room_limit AND count(*) FILTER(WHERE m.tenant_id=$2)<256
 ORDER BY count(m.room_id)::double precision/c.room_limit, (c.site=$3) DESC, n.node_id LIMIT 1`, d.timeout().String(), m.TenantID, m.Site).Scan(&r.NodeID, &r.Incarnation, &r.URL)
	if err == sql.ErrNoRows {
		return Route{}, ErrUnavailable
	}
	if err != nil {
		return Route{}, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO dynamic_cluster_meetings AS m(tenant_id,room_id,owner_id,node_id,incarnation,generation)
 VALUES($1,$2,$3,$4,$5,1) ON CONFLICT(tenant_id,room_id) DO UPDATE SET owner_id=EXCLUDED.owner_id,
 node_id=EXCLUDED.node_id,incarnation=EXCLUDED.incarnation,generation=m.generation+1,released=false,assigned_at=clock_timestamp()
 RETURNING generation`, m.TenantID, m.RoomID, m.OwnerID, r.NodeID, r.Incarnation).Scan(&r.Generation)
	if err != nil {
		return Route{}, err
	}
	return r, tx.Commit()
}

var ErrMeetingLimit = errors.New("cluster: organizer room limit reached")

func (d *Directory) CheckMeeting(ctx context.Context, m MeetingTarget, r Route) error {
	if d == nil || d.DB == nil {
		return ErrUnavailable
	}
	if !m.valid() || r.Account != m.Key() {
		return ErrStale
	}
	if m.Catalog {
		var ok bool
		err := d.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dynamic_cluster_nodes n
 JOIN dynamic_cluster_coordinators c USING(node_id,incarnation)
 WHERE n.node_id=$1 AND n.incarnation=$2 AND n.state='ready' AND n.heartbeat>clock_timestamp()-$3::interval)`,
			r.NodeID, r.Incarnation, d.timeout().String()).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok || r.Generation != 1 {
			return ErrStale
		}
		return nil
	}
	current, err := d.lookupMeeting(ctx, d.DB, m)
	if err == sql.ErrNoRows {
		return ErrStale
	}
	if err != nil {
		return err
	}
	if current.NodeID != r.NodeID || current.Incarnation != r.Incarnation || current.Generation != r.Generation {
		return ErrStale
	}
	return nil
}
