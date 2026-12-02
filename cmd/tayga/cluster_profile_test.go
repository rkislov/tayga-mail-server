//go:build darwin || linux

package main

// Opt-in, isolated process profiling. This file is linked only into test
// binaries; no diagnostics listener is added to the distributed server.
import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	imapclient "github.com/emersion/go-imap/client"
	"github.com/emersion/go-sasl"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

type profileStats struct {
	CPUSeconds                float64
	GOMAXPROCS                int
	HeapAlloc, HeapInuse, Sys uint64
	Goroutines                int
	TotalAlloc, PauseTotalNs  uint64
	NumGC                     uint32
}

func localProfileStats() (profileStats, error) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	var r syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &r); err != nil {
		return profileStats{}, err
	}
	cpu := float64(r.Utime.Sec+r.Stime.Sec) + float64(r.Utime.Usec+r.Stime.Usec)/1e6
	return profileStats{cpu, runtime.GOMAXPROCS(0), m.HeapAlloc, m.HeapInuse, m.Sys, runtime.NumGoroutine(), m.TotalAlloc, m.PauseTotalNs, m.NumGC}, nil
}

func TestClusterProfileProcess(t *testing.T) {
	path := os.Getenv("TAYGA_PROFILE_CHILD_CONFIG")
	if path == "" {
		t.Skip("profiling child process only")
	}
	var c config.Config
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/stats", func(w http.ResponseWriter, _ *http.Request) {
		stats, err := localProfileStats()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		json.NewEncoder(w).Encode(stats)
	})
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.Handle("/debug/pprof/heap", pprof.Handler("heap"))
	mux.Handle("/debug/pprof/goroutine", pprof.Handler("goroutine"))
	listener, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("TAYGA_PROFILE_DIAG_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go http.Serve(listener, mux)
	if err = runDynamicCluster(context.Background(), &c); err != nil {
		t.Fatal(err)
	}
}

func TestProfileDynamicCluster(t *testing.T) {
	out := os.Getenv("TAYGA_PROFILE_DIR")
	if out == "" {
		t.Skip("set TAYGA_PROFILE_DIR and isolated PostgreSQL test DSN")
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	store, dsn := postgresfixture.Open(t)
	ctx := context.Background()
	directory := &cluster.Directory{DB: store.DB()}
	if err := directory.Init(ctx); err != nil {
		t.Fatal(err)
	}
	tenant, err := store.CreateTenant(ctx, "isolated profile")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.CreateDomain(ctx, tenant.ID, "profile.test")
	if err != nil {
		t.Fatal(err)
	}
	// 8,000 directory entries, 2,000 populated mailboxes, 100,000 metadata rows.
	// Message bodies, NAS performance and antivirus are outside this workload.
	_, err = store.DB().ExecContext(ctx, `INSERT INTO users(id,tenant_id,domain_id,email,local_part,enabled,quota_bytes)
SELECT md5('profile-user-'||n)::uuid::text,$1,$2,'user'||n||'@profile.test','user'||n,true,1073741824 FROM generate_series(1,8000)n`, tenant.ID, domain.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.DB().ExecContext(ctx, `INSERT INTO mailboxes(id,user_id,name,path,uidnext)
SELECT md5('profile-box-'||n)::uuid::text,md5('profile-user-'||n)::uuid::text,'INBOX','',51 FROM generate_series(1,2000)n;
INSERT INTO messages(id,mailbox_id,uid,size,file_path,subject,from_addr,to_addr)
SELECT md5('profile-msg-'||n||'-'||m)::uuid::text,md5('profile-box-'||n)::uuid::text,m,10240,'synthetic-unread-body','Profile message','sender@profile.test','user'||n||'@profile.test'
FROM generate_series(1,2000)n CROSS JOIN generate_series(1,50)m; ANALYZE`)
	if err != nil {
		t.Fatal(err)
	}
	layer := auth.NewLayer(store, config.LDAPConfig{}, config.Default().MFA, config.OIDCConfig{})
	type account struct{ token, box string }
	accounts := make([]account, 2000)
	for i := range accounts {
		var user, box string
		if err = store.DB().QueryRowContext(ctx, `SELECT md5('profile-user-'||$1::text)::uuid::text,md5('profile-box-'||$1::text)::uuid::text`, i+1).Scan(&user, &box); err != nil {
			t.Fatal(err)
		}
		token, e := layer.Tokens.IssueTokens(ctx, user)
		if e != nil {
			t.Fatal(e)
		}
		accounts[i] = account{token.AccessToken, box}
	}
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, ".cluster-volume-id"), []byte("profile-isolated-volume\n"), 0600); err != nil {
		t.Fatal(err)
	}
	issue := testClusterCertificates(t)
	type node struct {
		role, diag string
		command    *exec.Cmd
		config     *config.Config
	}
	var nodes []node
	start := func(role, id string) node {
		c := config.Default()
		c.Storage = config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}}
		c.Server.Hostname = "profile.test"
		c.Server.SecretsKey = "isolated-profile-test-key"
		c.Log.File = filepath.Join(out, id+".log")
		c.Mailstore.Root = filepath.Join(root, "mail")
		c.HTTP.Listen = ""
		c.HTTP.TLSListen = ""
		c.HTTP.PublicURL = "https://profile.test"
		c.SMTP.MX = ""
		c.SMTP.Submission = ""
		c.SMTP.SMTPS = ""
		c.SMTP.OutboundDirect = false
		c.SMTP.Queue.Enabled = false
		c.IMAP.Listen = ""
		c.IMAP.IMAPS = ""
		c.POP3.Listen = ""
		c.POP3.POP3S = ""
		c.ManageSieve.Listen = ""
		c.Scan.Enabled = false
		c.Spam.Enabled = false
		c.Mattermost.Enabled = true
		cert, key, ca := issue(id)
		c.TLS.CertFile = cert
		c.TLS.KeyFile = key
		c.TLS.AutoGenerate = false
		c.TLS.CertsDir = filepath.Join(root, id+"-certs")
		c.Cluster = config.ClusterConfig{Role: role, NodeID: id, Capacity: 1, CertFile: cert, KeyFile: key, CAFile: ca, Frontends: []string{"profile-fe"}, MailPeers: []string{"profile-be"}, MailSharding: true, BasePort: freePorts(t, 20), VolumeID: "profile-isolated-volume"}
		if role == "backend" {
			c.Cluster.Listen = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
			c.Cluster.Endpoint = "https://" + c.Cluster.Listen
		} else {
			c.HTTP.TLSListen = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
			c.IMAP.IMAPS = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
		}
		if e := c.Validate(); e != nil {
			t.Fatal(e)
		}
		data, e := json.Marshal(c)
		if e != nil {
			t.Fatal(e)
		}
		path := filepath.Join(root, id+".json")
		if e = os.WriteFile(path, data, 0600); e != nil {
			t.Fatal(e)
		}
		port := fmt.Sprint(freePorts(t, 1))
		exe, e := os.Executable()
		if e != nil {
			t.Fatal(e)
		}
		cmd := exec.Command(exe, "-test.run=^TestClusterProfileProcess$", "-test.timeout=15m")
		cmd.Env = append(os.Environ(), "TAYGA_PROFILE_CHILD_CONFIG="+path, "TAYGA_PROFILE_DIAG_PORT="+port, "GOMAXPROCS="+profileProcessCores(t, role))
		log, e := os.Create(filepath.Join(out, id+"-process.log"))
		if e != nil {
			t.Fatal(e)
		}
		cmd.Stdout = log
		cmd.Stderr = log
		if e = cmd.Start(); e != nil {
			log.Close()
			t.Fatal(e)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait(); log.Close() })
		n := node{role, "http://127.0.0.1:" + port, cmd, c}
		nodes = append(nodes, n)
		return n
	}
	start("backend", "profile-be")
	wait := func(check func() bool) {
		deadline := time.Now().Add(45 * time.Second)
		for !check() {
			if time.Now().After(deadline) {
				t.Fatal("profiling node startup timeout; see process logs")
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	wait(func() bool { ns, e := directory.Nodes(ctx); return e == nil && len(ns) == 1 && ns[0].State == "ready" })
	fe := start("frontend", "profile-fe")
	roots := x509.NewCertPool()
	ca, e := os.ReadFile(fe.config.Cluster.CAFile)
	if e != nil || !roots.AppendCertsFromPEM(ca) {
		t.Fatal("test CA")
	}
	tlsConfig := &tls.Config{RootCAs: roots, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12}
	transport := &http.Transport{TLSClientConfig: tlsConfig, MaxIdleConnsPerHost: 128, MaxIdleConns: 128, ForceAttemptHTTP2: false}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	base := "https://" + fe.config.HTTP.TLSListen
	wait(func() bool {
		r, e := client.Get(base + "/readyz")
		if e != nil {
			return false
		}
		r.Body.Close()
		return r.StatusCode == 200
	})
	stats := func(n node) profileStats {
		r, e := http.Get(n.diag + "/stats")
		if e != nil {
			t.Fatal(e)
		}
		defer r.Body.Close()
		var s profileStats
		if e = json.NewDecoder(r.Body).Decode(&s); e != nil {
			t.Fatal(e)
		}
		return s
	}
	rss := func(n node) string {
		// /proc avoids a dependency on procps (minimal Linux images use busybox).
		if runtime.GOOS == "linux" {
			data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", n.command.Process.Pid))
			if err == nil {
				for _, line := range strings.Split(string(data), "\n") {
					if strings.HasPrefix(line, "VmRSS:") {
						fields := strings.Fields(line)
						if len(fields) > 1 {
							return fields[1] + "\n"
						}
					}
				}
			}
			return ""
		}
		b, _ := exec.Command("ps", "-p", fmt.Sprint(n.command.Process.Pid), "-o", "rss=").Output()
		return string(b)
	}
	type result struct {
		Name                                                             string
		StartedAt, FinishedAt                                            string
		WallClockSeconds, ClockGapSeconds                                float64
		Requests, Errors                                                 int
		RequestBudget, IssuedRequests                                    int
		IssueSeconds, GeneratorQueueWaitSeconds, GeneratorMaxQueueWaitMs float64
		Seconds, RPS, P50ms, P95ms, P99ms                                float64
		Before, After                                                    map[string]profileStats
		RSSKiB                                                           map[string]string
		SampledPeakRSSKiB                                                map[string]int64
		ErrorSamples                                                     []string
		GeneratorBefore, GeneratorAfter                                  profileStats
		AbortedOnWebSocketFailure                                        bool
		HTTPStages                                                       map[string]profileHTTPRouteSummary
	}
	var socketFailure atomic.Bool
	var mattermostChannel, mattermostTeam string
	var results []result
	run := func(name string, rps int, duration time.Duration, profile bool) {
		r := result{Name: name, Before: map[string]profileStats{}, After: map[string]profileStats{}, RSSKiB: map[string]string{}}
		for _, n := range nodes {
			r.Before[n.role] = stats(n)
		}
		var peakMu sync.Mutex
		r.SampledPeakRSSKiB = map[string]int64{}
		stopSample := make(chan struct{})
		sampleDone := make(chan struct{})
		if os.Getenv("TAYGA_PROFILE_WORKLOAD") == "mattermost" {
			go func() {
				defer close(sampleDone)
				ticker := time.NewTicker(time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-stopSample:
						return
					case <-ticker.C:
						for _, n := range nodes {
							value, _ := strconv.ParseInt(strings.TrimSpace(rss(n)), 10, 64)
							peakMu.Lock()
							if value > r.SampledPeakRSSKiB[n.role] {
								r.SampledPeakRSSKiB[n.role] = value
							}
							peakMu.Unlock()
						}
					}
				}
			}()
		} else {
			close(sampleDone)
		}
		var profiles sync.WaitGroup
		if profile {
			for _, n := range nodes {
				profiles.Add(1)
				go func(n node) {
					defer profiles.Done()
					resp, e := http.Get(n.diag + "/debug/pprof/profile?seconds=15")
					if e != nil {
						t.Error(e)
						return
					}
					defer resp.Body.Close()
					f, e := os.Create(filepath.Join(out, name+"-"+n.role+"-cpu.pprof"))
					if e != nil {
						t.Error(e)
						return
					}
					defer f.Close()
					io.Copy(f, resp.Body)
				}(n)
			}
		}
		var mu sync.Mutex
		var latencies []float64
		httpObservations := profileHTTPObservations{}
		var wg sync.WaitGroup
		jobs := make(chan int, 128)
		workers := 32
		if value := os.Getenv("TAYGA_PROFILE_HTTP_WORKERS"); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 512 {
				t.Fatal("TAYGA_PROFILE_HTTP_WORKERS must be 1..512")
			}
			workers = n
		}
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for index := range jobs {
					a := accounts[index%len(accounts)]
					if strings.HasPrefix(name, "large-mailbox-") {
						a = accounts[0]
					}
					path := "/api/v1/mail/mailboxes/" + a.box + "/messages?limit=50"
					if strings.HasPrefix(name, "mattermost-") {
						path = "/api/v4/users/me"
					}
					method, payload, expected := "GET", "", 200
					if strings.HasPrefix(name, "mattermost-history-") || strings.HasPrefix(name, "mattermost-mixed-") && index%10 >= 1 && index%10 <= 5 {
						path = "/api/v4/channels/" + mattermostChannel + "/posts?per_page=50"
					}
					if strings.HasPrefix(name, "mattermost-channels-") || strings.HasPrefix(name, "mattermost-mixed-") && index%10 == 6 {
						path = "/api/v4/users/me/teams/" + mattermostTeam + "/channels"
					}
					if strings.HasPrefix(name, "mattermost-mixed-") && index%10 == 0 {
						method = "POST"
						path = "/api/v4/posts"
						expected = 201
						encoded, _ := json.Marshal(map[string]string{"channel_id": mattermostChannel, "message": "Profile message: " + strings.Repeat("details Ж ", 20), "pending_post_id": fmt.Sprintf("%s-%d", name, index)})
						payload = string(encoded)
					}
					req, _ := http.NewRequest(method, base+path, strings.NewReader(payload))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Authorization", "Bearer "+a.token)
					begin := time.Now()
					resp, e := client.Do(req)
					ok := false
					if e == nil {
						if os.Getenv("TAYGA_PROFILE_WORKLOAD") == "mattermost" {
							data, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
							e = readErr
							if e == nil {
								var parsed any
								e = json.Unmarshal(data, &parsed)
								if e == nil {
									if strings.Contains(path, "/posts?") {
										v, _ := parsed.(map[string]any)
										order, _ := v["order"].([]any)
										if len(order) != 50 {
											e = fmt.Errorf("history has %d posts", len(order))
										}
									} else if method == "POST" {
										v, _ := parsed.(map[string]any)
										if v["id"] == nil || v["channel_id"] != mattermostChannel {
											e = fmt.Errorf("invalid post response")
										}
									} else if strings.HasSuffix(path, "/channels") {
										v, _ := parsed.([]any)
										if len(v) == 0 {
											e = fmt.Errorf("empty channel list")
										}
									} else {
										v, _ := parsed.(map[string]any)
										if v["id"] == nil {
											e = fmt.Errorf("invalid user response")
										}
									}
								}
							}
						} else {
							_, e = io.Copy(io.Discard, resp.Body)
						}
						resp.Body.Close()
						ok = e == nil && resp.StatusCode == expected
					}
					elapsed := float64(time.Since(begin)) / 1e6
					mu.Lock()
					latencies = append(latencies, elapsed)
					timing := ""
					if resp != nil {
						timing = resp.Header.Get("Server-Timing")
					}
					httpObservations.add(method, path, elapsed, timing)
					if !ok {
						r.Errors++
						if len(r.ErrorSamples) < 5 {
							code := 0
							if resp != nil {
								code = resp.StatusCode
							}
							r.ErrorSamples = append(r.ErrorSamples, fmt.Sprintf("%s %s: status=%d err=%v", method, path, code, e))
						}
					}
					mu.Unlock()
				}
			}()
		}
		generatorBefore, generatorErr := localProfileStats()
		if generatorErr != nil {
			t.Fatal(generatorErr)
		}
		r.GeneratorBefore = generatorBefore
		start := time.Now()
		// A Ticker drops ticks when the generator is descheduled (especially
		// while receiving tens of thousands of WS events). Issue a fixed budget
		// against monotonic deadlines instead; bounded queue backpressure and
		// response drain remain part of the measured completion rate.
		r.RequestBudget = int(float64(rps) * duration.Seconds())
		generation, stopGeneration := context.WithTimeout(context.Background(), duration+client.Timeout)
	issue:
		for index := 0; index < r.RequestBudget; index++ {
			if socketFailure.Load() {
				break issue
			}
			due := start.Add(time.Duration(index+1) * time.Second / time.Duration(rps))
			if wait := time.Until(due); wait > 0 {
				time.Sleep(wait)
			}
			queued := time.Now()
			select {
			case jobs <- index:
				r.IssuedRequests++
			case <-generation.Done():
				break issue
			}
			waited := time.Since(queued)
			r.GeneratorQueueWaitSeconds += waited.Seconds()
			if ms := float64(waited) / 1e6; ms > r.GeneratorMaxQueueWaitMs {
				r.GeneratorMaxQueueWaitMs = ms
			}
		}
		stopGeneration()
		r.AbortedOnWebSocketFailure = socketFailure.Load()
		r.IssueSeconds = time.Since(start).Seconds()
		if r.IssuedRequests != r.RequestBudget {
			if r.AbortedOnWebSocketFailure {
				t.Errorf("%s: aborted after WebSocket failure, issued %d/%d", name, r.IssuedRequests, r.RequestBudget)
			} else {
				t.Errorf("%s: issued %d/%d requests; generator queue saturated", name, r.IssuedRequests, r.RequestBudget)
			}
		}
		close(jobs)
		wg.Wait()
		close(stopSample)
		<-sampleDone
		end := time.Now()
		r.Seconds = end.Sub(start).Seconds()
		r.StartedAt = start.Format(time.RFC3339Nano)
		r.FinishedAt = end.Format(time.RFC3339Nano)
		r.WallClockSeconds = float64(end.UnixNano()-start.UnixNano()) / 1e9
		r.ClockGapSeconds = r.WallClockSeconds - r.Seconds
		if r.ClockGapSeconds > 1 || r.ClockGapSeconds < -1 {
			t.Errorf("%s: clock discontinuity %.3fs; profile invalid", name, r.ClockGapSeconds)
		}
		r.HTTPStages = httpObservations.summary()
		r.Requests = len(latencies)
		r.RPS = float64(r.Requests) / r.Seconds
		sort.Float64s(latencies)
		if len(latencies) > 0 {
			r.P50ms = latencies[len(latencies)*50/100]
			r.P95ms = latencies[len(latencies)*95/100]
			r.P99ms = latencies[len(latencies)*99/100]
		}
		for _, n := range nodes {
			r.After[n.role] = stats(n)
			r.RSSKiB[n.role] = rss(n)
		}
		generatorAfter, generatorErr := localProfileStats()
		if generatorErr != nil {
			t.Fatal(generatorErr)
		}
		r.GeneratorAfter = generatorAfter
		profiles.Wait()
		results = append(results, r)
		data, _ := json.MarshalIndent(results, "", "  ")
		if e := os.WriteFile(filepath.Join(out, "results.json"), data, 0600); e != nil {
			t.Fatal(e)
		}
		t.Logf("%s: %d requests, %d errors, %.1f rps, p95 %.2fms", name, r.Requests, r.Errors, r.RPS, r.P95ms)
		minimumRPS := float64(rps) * 0.95
		if rps >= 200 && minimumRPS < 200 {
			minimumRPS = 200
		}
		if os.Getenv("TAYGA_PROFILE_WORKLOAD") == "mattermost" && r.RPS < minimumRPS {
			t.Errorf("%s: achieved %.3f rps, minimum %.3f (offered %d)", name, r.RPS, minimumRPS, rps)
		}
		if r.Errors != 0 {
			t.Errorf("%s: %d failed HTTP requests", name, r.Errors)
		}
	}
	if os.Getenv("TAYGA_PROFILE_WORKLOAD") == "mattermost" {
		tokens := make([]string, len(accounts))
		for i, a := range accounts {
			tokens[i] = a.token
		}
		diagnostics := map[string]string{}
		for _, n := range nodes {
			diagnostics[n.role] = n.diag
		}
		profileMattermostWorkload(t, out, store, client, base, tlsConfig, tokens, &mattermostChannel, &mattermostTeam, func() { socketFailure.Store(true) }, diagnostics, run)
		for role, diag := range diagnostics {
			resp, e := http.Get(diag + "/debug/pprof/heap")
			if e != nil {
				t.Fatal(e)
			}
			f, e := os.Create(filepath.Join(out, role+"-heap.pprof"))
			if e != nil {
				resp.Body.Close()
				t.Fatal(e)
			}
			_, e = io.Copy(f, resp.Body)
			f.Close()
			resp.Body.Close()
			if e != nil {
				t.Fatal(e)
			}
		}
		return
	}
	run("warmup", 50, 10*time.Second, false)
	run("mail-list-50-rps", 50, 20*time.Second, false)
	run("mail-list-200-rps", 200, 20*time.Second, true)
	// Authenticated, selected native sessions include frontend public TLS,
	// the private mTLS tunnel and the backend IMAP session. The load generator
	// runs in this parent process, outside the two measured child processes.
	var sessions []*imapclient.Client
	defer func() {
		for _, c := range sessions {
			c.Terminate()
		}
	}()
	for i := 0; i < 2000; i++ {
		c, e := imapclient.DialTLS(fe.config.IMAP.IMAPS, tlsConfig)
		if e != nil {
			t.Fatal(e)
		}
		if e = c.Authenticate(sasl.NewOAuthBearerClient(&sasl.OAuthBearerOptions{Username: fmt.Sprintf("user%d@profile.test", i+1), Token: accounts[i].token})); e != nil {
			c.Terminate()
			t.Fatal(e)
		}
		if _, e = c.Select("INBOX", true); e != nil {
			c.Terminate()
			t.Fatal(e)
		}
		sessions = append(sessions, c)
	}
	for _, c := range sessions {
		if e := c.Noop(); e != nil {
			t.Fatal(e)
		}
	}
	run("2000-selected-imaps-plus-50-rps", 50, 20*time.Second, false)
	run("2000-selected-imaps-plus-200-rps", 200, 20*time.Second, false)
	run("mattermost-users-me-plus-2000-imaps", 50, 20*time.Second, false)
	_, err = store.DB().ExecContext(ctx, `INSERT INTO messages(id,mailbox_id,uid,size,file_path,subject,from_addr,to_addr)
SELECT md5('profile-large-msg-'||m)::uuid::text,md5('profile-box-1')::uuid::text,m,10240,'synthetic-unread-body','Profile large mailbox','sender@profile.test','user1@profile.test'
FROM generate_series(51,20000)m;
UPDATE mailboxes SET uidnext=20001 WHERE id=md5('profile-box-1')::uuid::text; ANALYZE`)
	if err != nil {
		t.Fatal(err)
	}
	run("large-mailbox-20000-plus-2000-imaps-10-rps", 10, 20*time.Second, true)
	run("large-mailbox-20000-plus-2000-imaps-30-rps", 30, 20*time.Second, false)
	for _, c := range sessions {
		if e := c.Noop(); e != nil {
			t.Fatal(e)
		}
	}
	for _, n := range nodes {
		resp, e := http.Get(n.diag + "/debug/pprof/heap")
		if e != nil {
			t.Fatal(e)
		}
		f, e := os.Create(filepath.Join(out, n.role+"-heap.pprof"))
		if e != nil {
			resp.Body.Close()
			t.Fatal(e)
		}
		io.Copy(f, resp.Body)
		f.Close()
		resp.Body.Close()
	}
}

// Opt-in CPU limits are recorded by the Mattermost fixture. Defaults preserve
// the original 2-core comparison; overrides allow testing the deployment sizing.
func profileProcessCores(t *testing.T, role string) string {
	t.Helper()
	value := os.Getenv("TAYGA_PROFILE_" + strings.ToUpper(role) + "_CORES")
	if value == "" {
		return "2"
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > 64 {
		t.Fatalf("invalid profile %s cores: %q", role, value)
	}
	return value
}
