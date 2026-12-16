// SPDX-License-Identifier: Apache-2.0
package cluster

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func recoveryExec(t *testing.T, d *Directory, query string, args ...any) {
	t.Helper()
	if _, err := d.DB.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func recoveryRoom(t *testing.T, d *Directory, m MeetingTarget) Route {
	t.Helper()
	r, err := d.ResolveMeeting(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	recoveryExec(t, d, `INSERT INTO dynamic_cluster_meeting_state
     (tenant_id,room_id,generation,revision,snapshot,expires_at,next_check)
     VALUES($1,$2,$3,7,$4,clock_timestamp()+interval '1 hour',clock_timestamp())`,
		m.TenantID, m.RoomID, r.Generation, []byte("opaque snapshot"))
	return r
}

func checkRecovery(t *testing.T, d *Directory, limit, transferred, remaining int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := d.ReassignMeetings(ctx, limit)
	if err != nil || got != (MeetingRecoveryReport{Transferred: transferred, Remaining: remaining}) {
		t.Fatalf("report=%+v err=%v want transferred=%d remaining=%d", got, err, transferred, remaining)
	}
}

func checkRecoveryRoute(t *testing.T, d *Directory, m MeetingTarget, expected Node, gen int64) {
	t.Helper()
	var node, boot, raw string
	var g, snap, rev int64
	err := d.DB.QueryRowContext(t.Context(), `SELECT m.node_id,m.incarnation,m.generation,s.generation,s.revision,s.snapshot
      FROM dynamic_cluster_meetings m JOIN dynamic_cluster_meeting_state s USING (tenant_id,room_id)
      WHERE m.tenant_id=$1 AND m.room_id=$2 AND m.owner_id=$3 AND NOT m.released`, m.TenantID, m.RoomID, m.OwnerID).
		Scan(&node, &boot, &g, &snap, &rev, &raw)
	if err != nil || node != expected.ID || boot != expected.Incarnation || g != gen || snap != 1 || rev != 7 || raw != "opaque snapshot" {
		t.Fatalf("assignment %s/%s/%d snapshot %d/%d err=%v", node, boot, g, snap, rev, err)
	}
}

func TestReassignMeetingsDrainSkipsCommands(t *testing.T) {
	ctx := t.Context()
	d := testDirectory(t)
	a := coordinator(t, d, "a", 10)
	busy, other := meetingTarget(), meetingTarget()
	first := recoveryRoom(t, d, busy)
	old := recoveryRoom(t, d, other)
	recoveryExec(t, d, `INSERT INTO dynamic_cluster_sfu_nodes(origin) VALUES ('https://sfu.test')`)
	recoveryExec(t, d, `INSERT INTO dynamic_cluster_sfu_reservations
     (tenant_id,room_id,origin,session_id,slots,node_limit,ready,expires_at,exclusive)
     VALUES ($1,$2,'https://sfu.test','session',1,20,1,clock_timestamp()+interval '30 seconds',false)`, other.TenantID, other.RoomID)
	b := coordinator(t, d, "b", 10)
	if err := d.Drain(ctx, a.ID, a.Incarnation); err != nil {
		t.Fatal(err)
	}
	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT 1 FROM dynamic_cluster_meetings WHERE room_id=$1 FOR UPDATE`, busy.RoomID); err != nil {
		t.Fatal(err)
	}
	checkRecovery(t, d, 1, 1, 1)
	checkRecoveryRoute(t, d, busy, a, 1)
	checkRecoveryRoute(t, d, other, b, 2)
	if err = d.CheckMeeting(ctx, busy, first); err != nil {
		t.Fatal(err)
	}
	if err = d.CheckMeeting(ctx, other, old); !errors.Is(err, ErrStale) {
		t.Fatalf("old route still active: %v", err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	checkRecovery(t, d, 100, 1, 0)
	checkRecovery(t, d, 100, 0, 0)
	checkRecoveryRoute(t, d, busy, b, 2)
	var kept bool
	err = d.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dynamic_cluster_sfu_reservations
 WHERE tenant_id=$1 AND room_id=$2 AND session_id='session' AND slots=1 AND ready=1)`, other.TenantID, other.RoomID).Scan(&kept)
	if err != nil || !kept {
		t.Fatalf("lost SFU reservation: %v", err)
	}
}

func TestReassignMeetingsExactBootAndRepeatedFailover(t *testing.T) {
	ctx := t.Context()
	d := testDirectory(t)
	a := coordinator(t, d, "a", 2)
	m := meetingTarget()
	recoveryRoom(t, d, m)
	register(t, d, "not-a-coordinator", 10)
	if err := d.Drain(ctx, a.ID, a.Incarnation); err != nil {
		t.Fatal(err)
	}
	expire(t, d, a)
	checkRecovery(t, d, 1, 0, 0)
	checkRecoveryRoute(t, d, m, a, 1)
	if err := d.Fence(ctx, a.ID, a.Incarnation, "old boot isolated"); err != nil {
		t.Fatal(err)
	}
	reboot := register(t, d, a.ID, 1)
	// The restarted backend must first opt in for its new incarnation.
	checkRecovery(t, d, 1, 0, 1)
	checkRecoveryRoute(t, d, m, a, 1)
	if err := d.RegisterCoordinator(ctx, reboot, "site-a", 2); err != nil {
		t.Fatal(err)
	}
	checkRecovery(t, d, 1, 1, 0)
	checkRecoveryRoute(t, d, m, reboot, 2)
	b := coordinator(t, d, "b", 2)
	expire(t, d, reboot)
	// The proof for the first boot must not cover the new one.
	checkRecovery(t, d, 1, 0, 0)
	checkRecoveryRoute(t, d, m, reboot, 2)
	if err := d.Fence(ctx, reboot.ID, reboot.Incarnation, "replacement isolated"); err != nil {
		t.Fatal(err)
	}
	checkRecovery(t, d, 1, 1, 0)
	checkRecoveryRoute(t, d, m, b, 3)
}

func TestReassignMeetingsFenceFirstAndCapacity(t *testing.T) {
	ctx := t.Context()
	d := testDirectory(t)
	a := coordinator(t, d, "a", 10)
	planned, lost := meetingTarget(), meetingTarget()
	recoveryRoom(t, d, planned)
	if err := d.Drain(ctx, a.ID, a.Incarnation); err != nil {
		t.Fatal(err)
	}
	b := coordinator(t, d, "b", 10)
	recoveryRoom(t, d, lost)
	if err := d.Fence(ctx, b.ID, b.Incarnation, "test fence"); err != nil {
		t.Fatal(err)
	}
	unhealthy := coordinator(t, d, "bad", 100)
	expire(t, d, unhealthy)
	c := coordinator(t, d, "c", 1)
	checkRecovery(t, d, 1, 1, 1)
	checkRecoveryRoute(t, d, lost, c, 2)
	checkRecoveryRoute(t, d, planned, a, 1)
	checkRecovery(t, d, 10, 0, 1)
	if err := d.Heartbeat(ctx, unhealthy.ID, unhealthy.Incarnation); err != nil {
		t.Fatal(err)
	}
	checkRecovery(t, d, 10, 1, 0)
	checkRecoveryRoute(t, d, planned, unhealthy, 2)
}

func TestReassignMeetingsQuotaAndQueueProgress(t *testing.T) {
	ctx := t.Context()
	d := testDirectory(t)
	a := coordinator(t, d, "a", 20)
	full, blocked, shared, next := meetingTarget(), meetingTarget(), meetingTarget(), meetingTarget()
	full.TenantID = "full"
	recoveryRoom(t, d, full)
	recoveryRoom(t, d, blocked)
	recoveryRoom(t, d, shared)
	duplicate := meetingTarget()
	duplicate.OwnerID = shared.OwnerID
	recoveryRoom(t, d, duplicate)
	recoveryRoom(t, d, next)
	if err := d.Fence(ctx, a.ID, a.Incarnation, "test fence"); err != nil {
		t.Fatal(err)
	}
	b := coordinator(t, d, "b", 400)
	// Tenant full and the first organizer cannot consume another slot.
	recoveryExec(t, d, `INSERT INTO dynamic_cluster_meetings(tenant_id,room_id,owner_id,node_id,incarnation,generation)
 SELECT 'full',md5(i::text)::uuid::text,'host-'||i,$1,$2,1 FROM generate_series(1,256) i`, b.ID, b.Incarnation)
	for i := range 7 {
		m := meetingTarget()
		m.OwnerID = blocked.OwnerID
		if i >= 4 {
			m.OwnerID = shared.OwnerID
		}
		if _, err := d.ResolveMeeting(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	// A one-row batch must skip the two older blocked rooms. The fourth
	// organizer slot cannot then be spent again on the next transfer.
	checkRecovery(t, d, 1, 1, 4)
	checkRecoveryRoute(t, d, full, a, 1)
	checkRecoveryRoute(t, d, blocked, a, 1)
	checkRecoveryRoute(t, d, shared, b, 2)
	checkRecovery(t, d, 10, 1, 3)
	checkRecoveryRoute(t, d, duplicate, a, 1)
	checkRecoveryRoute(t, d, next, b, 2)
	checkRecovery(t, d, 1, 0, 3)
	c := coordinator(t, d, "c", 20)
	checkRecovery(t, d, 1, 1, 2)
	checkRecoveryRoute(t, d, full, c, 2)
}

func TestReassignMeetingsSnapshotValidityAndWeights(t *testing.T) {
	ctx := t.Context()
	d := testDirectory(t)
	a := coordinator(t, d, "a", 20)
	for _, clause := range []string{"expires_at=clock_timestamp()-interval '1 hour'", "snapshot=NULL", "generation=2"} {
		m := meetingTarget()
		recoveryRoom(t, d, m)
		recoveryExec(t, d, fmt.Sprintf("UPDATE dynamic_cluster_meeting_state SET %s WHERE room_id=$1", clause), m.RoomID)
	}
	if _, err := d.ResolveMeeting(ctx, meetingTarget()); err != nil {
		t.Fatal(err)
	}
	retired := meetingTarget()
	recoveryRoom(t, d, retired)
	recoveryExec(t, d, `UPDATE dynamic_cluster_meetings SET released=true WHERE room_id=$1`, retired.RoomID)
	for range 6 {
		recoveryRoom(t, d, meetingTarget())
	}
	if err := d.Drain(ctx, a.ID, a.Incarnation); err != nil {
		t.Fatal(err)
	}
	coordinator(t, d, "b", 2)
	coordinator(t, d, "c", 4)
	checkRecovery(t, d, 3, 3, 3)
	nodes, err := d.Coordinators(ctx)
	if err != nil || len(nodes) != 3 || nodes[1].Rooms != 1 || nodes[2].Rooms != 2 {
		t.Fatalf("unbalanced: %+v %v", nodes, err)
	}
	checkRecovery(t, d, 10, 3, 0)
	checkRecovery(t, d, 10, 0, 0)
	for _, limit := range []int{-1, 0, 1001} {
		if _, err := d.ReassignMeetings(ctx, limit); err == nil {
			t.Fatalf("accepted limit %d", limit)
		}
	}
}

func TestReassignMeetingsCompetingWorkers(t *testing.T) {
	ctx := t.Context()
	d := testDirectory(t)
	a := coordinator(t, d, "a", 20)
	rooms := make([]MeetingTarget, 12)
	for i := range rooms {
		rooms[i] = meetingTarget()
		recoveryRoom(t, d, rooms[i])
	}
	b := coordinator(t, d, "b", 12)
	if err := d.Fence(ctx, a.ID, a.Incarnation, "isolated"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		report MeetingRecoveryReport
		err    error
	}
	results := make(chan result, 4)
	start := make(chan struct{})
	for range 4 {
		go func() {
			<-start
			r, err := d.ReassignMeetings(ctx, 5)
			results <- result{r, err}
		}()
	}
	close(start)
	transferred := 0
	for range 4 {
		v := <-results
		if v.err != nil || v.report.Transferred > 5 {
			t.Errorf("concurrent recovery: %+v %v", v.report, v.err)
		}
		transferred += v.report.Transferred
	}
	if transferred != len(rooms) {
		t.Fatalf("transferred %d of %d rooms", transferred, len(rooms))
	}
	for _, m := range rooms {
		checkRecoveryRoute(t, d, m, b, 2)
	}
}
