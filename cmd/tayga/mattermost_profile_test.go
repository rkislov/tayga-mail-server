//go:build darwin || linux

package main

// Opt-in profiling only. Uses the existing real FE/BE child processes and an
// isolated schema, never an externally configured production instance.
import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
	"golang.org/x/net/websocket"
)

// A full JSON decode still validates every frame; typed fields avoid map
// allocation for metadata the receipt audit does not use. Inner post JSON,
// sequence, markers and total deliveries remain checked separately below.
type profileSocketEvent struct {
	Event string `json:"event"`
	Seq   *int64 `json:"seq"`
	Data  struct {
		Post string `json:"post"`
	} `json:"data"`
}

func profileMattermostWorkload(t *testing.T, out string, st storage.Driver, client *http.Client, base string, tlsConfig *tls.Config, tokens []string, channel, team *string, abort func(), diagnostics map[string]string, run func(string, int, time.Duration, bool)) {
	t.Helper()
	ctx := context.Background()
	var ownerID string
	if e := st.DB().QueryRowContext(ctx, `SELECT md5('profile-user-1')::uuid::text`).Scan(&ownerID); e != nil {
		t.Fatal(e)
	}
	owner, e := st.GetUserByID(ctx, ownerID)
	if e != nil {
		t.Fatal(e)
	}
	*team = chat.ID(owner.TenantID)
	service := chat.New(st)
	// 100 channels, 1000 posts/channel, all 2000 active accounts in the hot channel,
	// ten non-hot memberships per account. Directory contains 8000 users.
	for i := 0; i < 100; i++ {
		c, e := service.CreateChannel(ctx, owner, fmt.Sprintf("profile-chat-%03d", i), fmt.Sprintf("Profile channel %d", i), "O")
		if e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			*channel = c.ID
		}
		_, e = st.DB().ExecContext(ctx, `INSERT INTO chat_members(channel_id,user_id)
 SELECT $1,md5('profile-user-'||n)::uuid::text FROM generate_series(1,2000)n WHERE $2=0 OR n%10=$2%10 ON CONFLICT DO NOTHING`, c.ID, i)
		if e != nil {
			t.Fatal(e)
		}
		_, e = st.DB().ExecContext(ctx, `INSERT INTO chat_posts(id,channel_id,user_id,message,created_at)
 SELECT substr(md5($1||'-'||n),1,26),$1,$2,repeat('Profile historical message ',20),1760000000000+n FROM generate_series(1,1000)n`, c.ID, ownerID)
		if e != nil {
			t.Fatal(e)
		}
	}
	_, e = st.DB().ExecContext(ctx, `INSERT INTO chat_member_history(id,channel_id,user_id,joined_at)
 SELECT channel_id||':'||user_id,channel_id,user_id,0 FROM chat_members m WHERE NOT EXISTS(SELECT 1 FROM chat_member_history h WHERE h.channel_id=m.channel_id AND h.user_id=m.user_id AND h.left_at IS NULL); ANALYZE`)
	if e != nil {
		t.Fatal(e)
	}
	writeJSON := func(name string, v any) {
		t.Helper()
		b, e := json.MarshalIndent(v, "", "  ")
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(out, name), b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	// The profile DB instance is disposable and dedicated to this run. Explicit
	// public qualification avoids installing the extension in a fixture schema.
	if _, e = st.DB().ExecContext(ctx, `SELECT public.pg_stat_statements_reset()`); e != nil {
		t.Fatal(e)
	}
	duration := 20 * time.Second
	socketTargets := []int{400, 2000}
	capture := true
	if os.Getenv("TAYGA_PROFILE_MM_SMOKE") == "1" {
		duration = 2 * time.Second
		socketTargets = []int{4, 20}
		capture = false
	}
	client.Timeout = 5 * time.Second
	var activeSockets int
	var expectedPosted int64
	phase := func(name string, rps int, d time.Duration) {
		if _, e := st.DB().ExecContext(ctx, `SELECT public.pg_stat_statements_reset()`); e != nil {
			t.Fatal(e)
		}
		var sessionsBefore int64
		if e := st.DB().QueryRowContext(ctx, `SELECT sessions FROM pg_stat_database WHERE datname=current_database()`).Scan(&sessionsBefore); e != nil {
			t.Fatal(e)
		}
		beforeCPU := mattermostPostgresCPU()
		start := time.Now()
		run(name, rps, d, capture)
		afterCPU := mattermostPostgresCPU()
		var sessionsAfter int64
		if e := st.DB().QueryRowContext(ctx, `SELECT sessions FROM pg_stat_database WHERE datname=current_database()`).Scan(&sessionsAfter); e != nil {
			t.Fatal(e)
		}
		writeJSON(name+"-postgres-sessions.json", map[string]any{"opened_sessions_delta": sessionsAfter - sessionsBefore, "scope": "whole dedicated test database, cumulative pg_stat_database counters; statistics may lag"})

		cpu := 0.0
		for pid, value := range afterCPU {
			cpu += value - beforeCPU[pid]
		}
		writeJSON(name+"-postgres-cpu.json", map[string]any{"final_live_process_cpu_seconds_lower_bound": cpu, "wall_seconds": time.Since(start).Seconds(), "final_live_process_cores_lower_bound": cpu / time.Since(start).Seconds(), "process_count": len(afterCPU), "scope": "INCOMPLETE CPU: exited PostgreSQL processes omitted; do not use for sizing; dedicated local instance"})
		rows, e := st.DB().QueryContext(ctx, `SELECT query,calls,total_exec_time,rows,shared_blks_hit,shared_blks_read,temp_blks_written FROM public.pg_stat_statements WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database()) ORDER BY total_exec_time DESC LIMIT 20`)
		if e != nil {
			t.Fatal(e)
		}
		var all []map[string]any
		for rows.Next() {
			var query string
			var calls, n, hit, read, temp int64
			var ms float64
			if e = rows.Scan(&query, &calls, &ms, &n, &hit, &read, &temp); e != nil {
				rows.Close()
				t.Fatal(e)
			}
			all = append(all, map[string]any{"query": query, "calls": calls, "execution_ms": ms, "rows": n, "shared_hits": hit, "shared_reads": read, "temp_blocks_written": temp})
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			t.Fatal(e)
		}
		writeJSON(name+"-sql.json", all)
		// Activity batching may make this query too cheap to remain in top20.
		// Capture every matching normalized UPDATE rather than treating an
		// absent top20 entry as zero calls.
		var activityCalls, activityRows int64
		var activityMS float64
		if e := st.DB().QueryRowContext(ctx, `SELECT COALESCE(sum(calls),0)::bigint,COALESCE(sum(rows),0)::bigint,COALESCE(sum(total_exec_time),0) FROM public.pg_stat_statements WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database()) AND query LIKE 'UPDATE chat_sessions%'`).Scan(&activityCalls, &activityRows, &activityMS); e != nil {
			t.Fatal(e)
		}
		writeJSON(name+"-activity-updates.json", map[string]any{"calls": activityCalls, "rows": activityRows, "execution_ms": activityMS, "scope": "all matching UPDATE chat_sessions statements on the dedicated database, not limited to top20"})

		if activeSockets > 0 {
			var posts int64
			if e := st.DB().QueryRowContext(ctx, `SELECT count(*) FROM chat_posts WHERE pending_id LIKE $1`, name+"-%").Scan(&posts); e != nil {
				t.Fatal(e)
			}
			expectedPosted += posts * int64(activeSockets)
		}
	}
	plan := func(name string) {
		var raw []byte
		err := st.DB().QueryRowContext(ctx, `EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) SELECT id,channel_id,user_id,root_id,message,created_at,pending_id,(SELECT COUNT(*) FROM chat_posts replies WHERE replies.root_id=chat_posts.id AND replies.root_id<>''),props,post_type,attachments FROM chat_posts WHERE channel_id=$1 AND created_at>$2 ORDER BY created_at DESC,id DESC LIMIT $3 OFFSET $4`, *channel, 0, 50, 0).Scan(&raw)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(out, name+"-history-plan.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	focus := os.Getenv("TAYGA_PROFILE_MM_FOCUS") == "1"
	if focus {
		socketTargets = []int{2000}
	}
	plan("before-workload")
	if !focus {
		phase("mattermost-users-me-no-ws-50-rps", 50, duration)
		phase("mattermost-history-no-ws-50-rps", 50, duration)
		phase("mattermost-channels-no-ws-50-rps", 50, duration)
		phase("mattermost-mixed-no-ws-50-rps", 50, duration)
	}
	type receipt struct {
		seen       map[int]bool
		duplicates int
	}
	var mu sync.Mutex
	receipts := map[string]*receipt{}
	var received, closed, sequenceErrors, payloadErrors atomic.Int64
	var stopping atomic.Bool
	var readers sync.WaitGroup
	var dumps sync.WaitGroup
	defer dumps.Wait()
	var sockets []*websocket.Conn
	stop := make(chan struct{})
	defer close(stop)
	defer func() {
		stopping.Store(true)
		for _, ws := range sockets {
			ws.Close()
		}
		readers.Wait()
	}()
	open := func(target int) {
		for len(sockets) < target {
			index := len(sockets)
			cfg, e := websocket.NewConfig("wss"+strings.TrimPrefix(base, "https")+"/api/v4/websocket", base)
			if e != nil {
				t.Fatal(e)
			}
			cfg.TlsConfig = tlsConfig.Clone()
			cfg.Dialer = &net.Dialer{Timeout: 10 * time.Second}
			ws, e := websocket.DialConfig(cfg)
			if e != nil {
				t.Fatal("WebSocket connect", index, e)
			}
			ws.SetDeadline(time.Now().Add(10 * time.Second))
			e = websocket.JSON.Send(ws, map[string]any{"seq": 1, "action": "authentication_challenge", "data": map[string]string{"token": tokens[index%len(tokens)]}})
			if e != nil {
				ws.Close()
				t.Fatal(e)
			}
			var ack, hello map[string]any
			if e = websocket.JSON.Receive(ws, &ack); e != nil || ack["status"] != "OK" {
				ws.Close()
				t.Fatal("WebSocket authentication", index, ack, e)
			}
			if e = websocket.JSON.Receive(ws, &hello); e != nil || hello["event"] != "hello" {
				ws.Close()
				t.Fatal("WebSocket hello", index, hello, e)
			}
			ws.SetDeadline(time.Time{})
			sockets = append(sockets, ws)
			readers.Add(1)
			go func(ws *websocket.Conn, index int) {
				defer readers.Done()
				var nextSeq float64 = 1
				for {
					var event profileSocketEvent
					if e := websocket.JSON.Receive(ws, &event); e != nil {
						if stopping.Load() {
							return
						}
						failures := closed.Add(1)
						if failures == 1 {
							abort()
							dumps.Add(1)
							go func() {
								defer dumps.Done()
								client := &http.Client{Timeout: 3 * time.Second}
								for role, diag := range diagnostics {
									resp, err := client.Get(diag + "/debug/pprof/goroutine?debug=2")
									if err != nil {
										continue
									}
									file, err := os.Create(filepath.Join(out, role+"-first-close-goroutines.txt"))
									if err == nil {
										_, _ = io.Copy(file, io.LimitReader(resp.Body, 32<<20))
										file.Close()
									}
									resp.Body.Close()
								}
							}()
						}
						if failures <= 3 {
							t.Logf("WebSocket %d closed: %v", index, e)
						}
						return
					}
					if event.Event != "" {
						if event.Seq == nil || float64(*event.Seq) != nextSeq {
							sequenceErrors.Add(1)
						}
						nextSeq++
					}
					if event.Event != "posted" {
						continue
					}
					received.Add(1)
					raw := event.Data.Post
					var post struct {
						Message string `json:"message"`
					}
					if json.Unmarshal([]byte(raw), &post) != nil {
						payloadErrors.Add(1)
						continue
					}
					if !strings.HasPrefix(post.Message, "profile-check-") {
						continue
					}
					mu.Lock()
					r := receipts[post.Message]
					if r == nil {
						r = &receipt{seen: map[int]bool{}}
						receipts[post.Message] = r
					}
					if r.seen[index] {
						r.duplicates++
					}
					r.seen[index] = true
					mu.Unlock()
				}
			}(ws, index)
			go func(ws *websocket.Conn) {
				ticker := time.NewTicker(20 * time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-stop:
						return
					case <-ticker.C:
						ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
						if websocket.JSON.Send(ws, map[string]any{"seq": 2, "action": "ping"}) != nil {
							return
						}
					}
				}
			}(ws)
		}
	}
	type wsResult struct {
		Name                          string
		Sockets, Received, Duplicates int
		Closed                        int64
		WaitSeconds                   float64
		TotalPostedEvents             int64
		ExpectedPostedEvents          int64
		SequenceErrors                int64
		PayloadErrors                 int64
	}
	var wsResults []wsResult
	check := func(name string) {
		message := "profile-check-" + name + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		b, _ := json.Marshal(map[string]string{"channel_id": *channel, "message": message, "pending_post_id": message})
		req, _ := http.NewRequest("POST", base+"/api/v4/posts", strings.NewReader(string(b)))
		req.Header.Set("Authorization", "Bearer "+tokens[0])
		req.Header.Set("Content-Type", "application/json")
		resp, e := client.Do(req)
		if e != nil {
			t.Error("delivery marker HTTP", e)
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 201 {
			t.Error("delivery marker status", resp.StatusCode)
			return
		}
		expectedPosted += int64(len(sockets))
		start := time.Now()
		var n, duplicates int
		for time.Since(start) < 15*time.Second {
			mu.Lock()
			if r := receipts[message]; r != nil {
				n = len(r.seen)
				duplicates = r.duplicates
			}
			mu.Unlock()
			if n == len(sockets) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		r := wsResult{name, len(sockets), n, duplicates, closed.Load(), time.Since(start).Seconds(), received.Load(), expectedPosted, sequenceErrors.Load(), payloadErrors.Load()}
		wsResults = append(wsResults, r)
		writeJSON("websocket-results.json", wsResults)
		t.Logf("%s WebSocket delivery: %d/%d, closed %d, duplicates %d, wait %.2fs", name, n, len(sockets), r.Closed, duplicates, r.WaitSeconds)
		if n != len(sockets) || duplicates != 0 || r.Closed != 0 || r.TotalPostedEvents != r.ExpectedPostedEvents || r.SequenceErrors != 0 || r.PayloadErrors != 0 {
			t.Errorf("WebSocket delivery incomplete: %+v", r)
		}
	}
	for _, target := range socketTargets {
		open(target)
		activeSockets = len(sockets)
		check(fmt.Sprintf("connected-%d", target))
		if !focus {
			phase(fmt.Sprintf("mattermost-users-me-%d-ws-idle-1-rps", target), 1, duration)
			phase(fmt.Sprintf("mattermost-mixed-%d-ws-50-rps", target), 50, duration)
		}
		check(fmt.Sprintf("after-mixed-%d", target))
	}
	stressRPS := 200
	if value := os.Getenv("TAYGA_PROFILE_MM_STRESS_RPS"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 1000 {
			t.Fatal("TAYGA_PROFILE_MM_STRESS_RPS must be 1..1000")
		}
		stressRPS = n
	}
	stressDuration := duration
	if seconds := os.Getenv("TAYGA_PROFILE_MM_STRESS_SECONDS"); seconds != "" {
		n, err := strconv.Atoi(seconds)
		if err != nil || n < 1 || n > 300 {
			t.Fatal("TAYGA_PROFILE_MM_STRESS_SECONDS must be 1..300")
		}
		stressDuration = time.Duration(n) * time.Second
	}
	type activitySnapshot struct{ expires, last int64 }
	readActivity := func() map[string]activitySnapshot {
		rows, err := st.DB().QueryContext(ctx, `SELECT session_id,expires_at,last_activity_at FROM chat_sessions`)
		if err != nil {
			t.Fatal(err)
		}
		result := map[string]activitySnapshot{}
		for rows.Next() {
			var id string
			var a activitySnapshot
			if err = rows.Scan(&id, &a.expires, &a.last); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			result[id] = a
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	beforeActivity := readActivity()
	phase(fmt.Sprintf("mattermost-mixed-%d-ws-%d-rps", len(sockets), stressRPS), stressRPS, stressDuration)
	check("final")
	afterActivity := readActivity()
	now := time.Now().UnixMilli()
	var changedExpiry, stale, expired, newSessions int
	var oldestAge int64
	for id, a := range afterActivity {
		if before, ok := beforeActivity[id]; ok {
			if before.expires != a.expires {
				changedExpiry++
			}
		} else {
			newSessions++
		}
		age := now - a.last
		if age > oldestAge {
			oldestAge = age
		}
		if age > 61000 {
			stale++
		}
		if a.expires <= now {
			expired++
		}
	}
	writeJSON("session-activity.json", map[string]any{"sessions": len(afterActivity), "changed_expiries": changedExpiry, "new_sessions": newSessions, "expired_sessions": expired, "older_than_61s": stale, "oldest_activity_age_ms": oldestAge, "grace_ms": 1000, "scope": "after the final marker, fresh session activity allows one second observation grace; authorization expiry has no grace"})
	if changedExpiry != 0 || expired != 0 || stale != 0 {
		t.Errorf("session activity invalid: expiry changes=%d, expired=%d, older than61s=%d", changedExpiry, expired, stale)
	}
	plan("after-workload")
	var persisted int
	if e = st.DB().QueryRowContext(ctx, `SELECT count(*) FROM chat_posts WHERE pending_id LIKE 'mattermost-mixed-%'`).Scan(&persisted); e != nil {
		t.Fatal(e)
	}
	writeJSON("fixture.json", map[string]any{"directory_users": 8000, "token_accounts": 2000, "channels": 100, "seed_posts": 100000, "posts_bytes": len(strings.Repeat("Profile historical message ", 20)), "hot_channel_members": 2000, "sockets": len(sockets), "persisted_workload_posts": persisted, "phase_seconds": duration.Seconds(), "stress_phase_seconds": stressDuration.Seconds(), "stress_target_rps": stressRPS, "public_transport": "TLS", "private_transport": "mTLS", "pacing": "fixed request budget, monotonic deadlines, bounded queue128, completion time includes backpressure and drain", "http_workers_override": os.Getenv("TAYGA_PROFILE_HTTP_WORKERS"), "backend_count": 1, "frontend_count": 1, "backend_gomaxprocs": profileProcessCores(t, "backend"), "frontend_gomaxprocs": profileProcessCores(t, "frontend"), "sql_scope": "dedicated disposable PostgreSQL instance; includes HA/background queries", "focus": focus, "smoke": !capture})
}

func mattermostPostgresCPU() map[string]float64 {
	result := map[string]float64{}
	master := os.Getenv("TAYGA_PROFILE_PG_PID")
	if master == "" {
		return result
	}
	b, err := exec.Command("ps", "-axo", "pid=,ppid=,time=").Output()
	if err != nil {
		return result
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != master && fields[1] != master {
			continue
		}
		parts := strings.Split(fields[2], ":")
		seconds := 0.0
		for _, p := range parts {
			v, e := strconv.ParseFloat(p, 64)
			if e != nil {
				seconds = 0
				break
			}
			seconds = seconds*60 + v
		}
		result[fields[0]] = seconds
	}
	return result
}
