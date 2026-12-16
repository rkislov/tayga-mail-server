// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/zaf/g711"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/mediaserver"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

func TestLinePoolConfig(t *testing.T) {
	cfg := Config{Listen: "127.0.0.1:5068", TrustedPeer: "127.0.0.1:5070", Origin: "https://mail.example.test"}
	r := Route{Number: "7001", Room: "tms-" + strings.Repeat("a", 32)}
	for i := range MaxLines {
		name := fmt.Sprintf("TAYGA_TEST_LINE_%03d", i)
		t.Setenv(name, fmt.Sprintf("fixture-only-access-token-%d", i))
		r.Lines = append(r.Lines, Line{TokenEnv: name})
	}
	cfg.Routes = []Route{r}
	check(t, cfg.validate())
	if cfg.LineCount() != MaxLines {
		t.Fatal("incorrect line count")
	}
	bad := func(reason string, route Route) {
		t.Helper()
		cfg.Routes = []Route{route}
		if cfg.validate() == nil {
			t.Errorf("accepted %s", reason)
		}
	}
	t.Setenv("EXTRA", "fixture-only-extra-token")
	copy := r
	copy.Lines = append(copy.Lines, Line{TokenEnv: "EXTRA"})
	bad("too many lines", copy)
	copy = r
	copy.TokenEnv = "TAYGA_TEST_LINE_000"
	bad("mixed single and pooled credentials", copy)
	copy = r
	copy.Lines = []Line{}
	bad("empty pool", copy)
	t.Setenv("TAYGA_DUPLICATE_TOKEN", os.Getenv(r.Lines[0].TokenEnv))
	copy.Lines = []Line{r.Lines[0], {TokenEnv: "TAYGA_DUPLICATE_TOKEN"}}
	bad("same token via different references", copy)
}

type loadNode struct {
	client meetingmedia.Client
}

// Measure incoming response headers including connection-pool queueing.
// The actual meeting state is still decoded and validated by the gateway.
type pilotTransport struct {
	*http.Transport
	live     atomic.Bool
	mu       sync.Mutex
	sessions map[string]bool
	samples  []time.Duration
	failed   int
}

func (m *pilotTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !m.live.Load() || !strings.HasSuffix(req.URL.Path, "/state") {
		return m.Transport.RoundTrip(req)
	}
	start := time.Now()
	res, err := m.Transport.RoundTrip(req)
	elapsed := time.Since(start)
	m.mu.Lock()
	m.samples = append(m.samples, elapsed)
	if err != nil || res.StatusCode < 200 || res.StatusCode >= 300 {
		m.failed++
	} else {
		m.sessions[req.URL.Path] = true
	}
	m.mu.Unlock()
	return res, err
}

func (m *pilotTransport) report(t *testing.T, n, frames int) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	count := len(m.samples)
	if count > 0 {
		sort.Slice(m.samples, func(i, j int) bool { return m.samples[i] < m.samples[j] })
		t.Logf("live state requests=%d sessions=%d/%d failures=%d p95=%s max=%s", count, len(m.sessions), n, m.failed, m.samples[(95*count-1)/100].Round(time.Microsecond), m.samples[count-1].Round(time.Microsecond))
	}
	// A three-second sample spans the 2.5 s audio heartbeat.
	if m.failed > 0 || frames >= 150 && len(m.sessions) != n {
		t.Error("state requests did not succeed on all active calls")
	}
}

type pilotGateway struct {
	timing *pilotTransport
	server *Server
	peers  []*phone
	nodes  []loadNode
}

func makePilot(t *testing.T, n int) *pilotGateway {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.SQLite.Path = filepath.Join(dir, "db")
	cfg.FlowSync.Enabled = false
	cfg.VKS.Enabled = true
	cfg.VKS.Provider = string(vks.ProviderSFU)
	cfg.HTTP.PublicURL = "https://mail.example.test"
	st, err := storage.Open(ctx, cfg.Storage)
	check(t, err)
	t.Cleanup(func() { st.Close() })
	layer := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	tenant, err := st.CreateTenant(ctx, "SIP load test")
	check(t, err)
	domain, err := st.CreateDomain(ctx, tenant.ID, "example.test")
	check(t, err)
	user := func(index int) (*storage.User, Line) {
		name := fmt.Sprintf("user%03d", index)
		u, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: name + "@example.test", LocalPart: name, Enabled: true, Roles: storage.RoleUser, AuthSource: "local"})
		check(t, err)
		pair, err := layer.Tokens.IssueTokens(ctx, u.ID)
		check(t, err)
		file := filepath.Join(dir, name+".token")
		check(t, os.WriteFile(file, []byte(pair.AccessToken), 0600))
		return u, Line{TokenFile: file}
	}
	gw, peer := loopback(t), loopback(t)
	p := &pilotGateway{}
	spec := Config{Listen: gw.LocalAddr().String(), TrustedPeer: peer.LocalAddr().String(), CAFile: filepath.Join(dir, "ca.pem")}
	for i := 0; i < n; i += 2 {
		owner, lineA := user(i)
		guest, lineB := user(i + 1)
		room, err := (vks.Meetings{Store: st, Policy: vks.Effective{Enabled: true, Provider: vks.ProviderSFU}}).Create(ctx, owner, "Local gateway pilot", []string{guest.ID})
		check(t, err)
		number := strconv.Itoa(7001 + i/2)
		spec.Routes = append(spec.Routes, Route{Number: number, Room: room.Room, Lines: []Line{lineA, lineB}})
		for _, pt := range []uint8{0, 8} {
			p.peers = append(p.peers, &phone{sip: peer, audio: loopback(t), target: gw.LocalAddr(), extension: number, id: uuid.NewString(), pt: pt})
		}
	}
	// The coordinator reserves a minimum of six stage positions per room.
	// Only two of each six positions carry a live participant in this pilot.
	const key = "local-sip-capacity-test-only-media-token"
	t.Setenv("TAYGA_PILOT_MEDIA_TOKEN", key)
	cfg.Meetings = config.MeetingsConfig{MediaTokenEnv: "TAYGA_PILOT_MEDIA_TOKEN", MediaCAFile: spec.CAFile, RoomCapacity: 6}
	var cert []byte
	for range 2 {
		node, err := mediaserver.Start(ctx, mediaserver.Options{Listen: "127.0.0.1:0", Token: key, Capacity: 720})
		check(t, err)
		t.Cleanup(node.Close)
		ep := httptest.NewTLSServer(node)
		t.Cleanup(ep.Close)
		cert = append(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ep.Certificate().Raw})...)
		cfg.Meetings.Nodes = append(cfg.Meetings.Nodes, config.MeetingNodeConfig{URL: ep.URL, Capacity: 720})
		p.nodes = append(p.nodes, loadNode{meetingmedia.Client{Origin: ep.URL, Token: key, HTTP: ep.Client()}})
	}
	check(t, os.WriteFile(spec.CAFile, cert, 0600))
	svc, err := meetings.Start(ctx, cfg.Meetings)
	check(t, err)
	t.Cleanup(svc.Close)
	api := httpapi.New(cfg, slog.Default(), st, layer, nil, nil, nil)
	api.SetMeetings(svc)
	web := httptest.NewTLSServer(api.Handler())
	t.Cleanup(web.Close)
	spec.Origin = web.URL
	raw, err := json.Marshal(spec)
	check(t, err)
	path := filepath.Join(dir, "gateway.json")
	check(t, os.WriteFile(path, raw, 0600))
	loaded, err := ReadConfig(path)
	check(t, err)
	p.server, err = New(loaded)
	check(t, err)
	p.timing = &pilotTransport{Transport: p.server.http.Transport.(*http.Transport), sessions: make(map[string]bool, n)}
	p.server.http.Transport = p.timing
	done := make(chan error, 1)
	go func() { done <- p.server.serve(ctx, gw) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return p
}

func (p *pilotGateway) occupancy(t *testing.T, want int) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		p.server.mu.Lock()
		dialogs := len(p.server.sessions)
		leased := len(p.peers)
		for _, slots := range p.server.spare {
			leased -= len(slots)
		}
		p.server.mu.Unlock()
		total := 0
		var counts []int
		for _, node := range p.nodes {
			h, err := node.client.Health(t.Context())
			check(t, err)
			counts = append(counts, h.Peers)
			total += h.Peers
		}
		if dialogs == want && leased == want && total == want {
			t.Logf("dialogs=%d leased=%d WebRTC peers by SFU=%v", dialogs, leased, counts)
			return
		}
		if time.Now().After(end) {
			t.Fatalf("want %d, got %d SIP dialogs, %d leased lines and %d SFU peers", want, dialogs, leased, total)
		}
	}
}

// Two 50 Hz bins uniquely identify each sender in the 460-way pilot.
// Paired callers differ at both frequencies, even across a row boundary.
func signature(i int) (int, int) { return 400 + 50*((i+i/22)%22), 1700 + 50*(i%22) }

func pilotTone(i int, pt uint8) []byte {
	lo, hi := signature(i)
	payload := make([]byte, frameSamples)
	for j := range payload {
		phase := 2 * math.Pi * float64(j) / 8000
		sample := int16(6500 * (math.Sin(float64(lo)*phase) + math.Sin(float64(hi)*phase)))
		if pt == 8 {
			payload[j] = g711.EncodeAlawFrame(sample)
		} else {
			payload[j] = g711.EncodeUlawFrame(sample)
		}
	}
	return payload
}

type capture struct {
	frames [][frameSamples]byte
	err    error
}

// Read continuously during call setup so queued G.711 silence cannot hide
// later packets. Defer signal analysis until all live calls have finished.
func (c *capture) read(p *phone, record *atomic.Bool) {
	var raw [2048]byte
	source := p.audioDest.AddrPort()
	for {
		n, addr, err := p.audio.ReadFromUDPAddrPort(raw[:])
		if err != nil {
			if !os.IsTimeout(err) {
				c.err = err
			}
			return
		}
		if !record.Load() {
			continue
		}
		var packet rtp.Packet
		if packet.Unmarshal(raw[:n]) != nil || packet.Version != 2 || packet.PayloadType != p.pt || len(packet.Payload) != frameSamples || source.Port() != addr.Port() || source.Addr().Unmap() != addr.Addr().Unmap() {
			c.err = fmt.Errorf("unexpected RTP packet or sender")
			return
		}
		if len(c.frames) < cap(c.frames) {
			c.frames = append(c.frames, [frameSamples]byte(packet.Payload))
		}
	}
}

// Goertzel magnitude for one complete 20 ms bin.
func magnitude(pcm *[frameSamples]float64, hz int) float64 {
	k := 2 * math.Cos(2*math.Pi*float64(hz)/8000)
	var a, b float64
	for _, sample := range pcm {
		a, b = sample+k*a-b, a
	}
	return math.Sqrt(a*a+b*b-k*a*b) / frameSamples
}

func (c *capture) verified(index int, pt uint8) int {
	ownA, ownB := signature(index)
	wantA, wantB := signature(index ^ 1)
	good := 0
	for _, frame := range c.frames {
		var pcm [frameSamples]float64
		for j, b := range frame {
			if pt == 8 {
				pcm[j] = float64(g711.DecodeAlawFrame(b))
			} else {
				pcm[j] = float64(g711.DecodeUlawFrame(b))
			}
		}
		if magnitude(&pcm, wantA) > 800 && magnitude(&pcm, wantB) > 800 && magnitude(&pcm, ownA) < 650 && magnitude(&pcm, ownB) < 650 {
			good++
		}
	}
	return good
}

func TestSIPCapacityPilot(t *testing.T) {
	raw := os.Getenv("TAYGA_TEST_SIP_LINES")
	if raw == "" {
		t.Skip("set TAYGA_TEST_SIP_LINES to an even value from 2 to 460")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 2 || n > MaxLines || n%2 != 0 {
		t.Fatal("TAYGA_TEST_SIP_LINES must be even, 2..460")
	}
	frames := 200
	if value := os.Getenv("TAYGA_TEST_SIP_FRAMES"); value != "" {
		frames, err = strconv.Atoi(value)
		if err != nil || frames < 50 || frames > 1500 {
			t.Fatal("TAYGA_TEST_SIP_FRAMES must be in 50..1500")
		}
	}
	tonesPerLine := frames
	alternating := os.Getenv("TAYGA_TEST_SIP_TURNS") == "1"
	if alternating {
		if frames%100 != 0 {
			t.Fatal("turn taking needs a multiple of 100 frames")
		}
		tonesPerLine /= 2
	}
	setup := time.Now()
	pilot := makePilot(t, n)
	t.Logf("local API, SQLite and two SFUs ready for %d rooms in %s, GOMAXPROCS=%d", n/2, time.Since(setup).Round(time.Millisecond), runtime.GOMAXPROCS(0))
	var readers sync.WaitGroup
	var recording atomic.Bool
	captures := make([]capture, n)
	packets := make([]rtp.Packet, n)
	tones := make([][]byte, n)
	mute := [][]byte{bytes.Repeat([]byte{0xff}, frameSamples), bytes.Repeat([]byte{0xd5}, frameSamples)}
	start := time.Now()
	for i, p := range pilot.peers {
		p.connect(t)
		captures[i].frames = make([][frameSamples]byte, 0, frames+32)
		readers.Go(func() { captures[i].read(p, &recording) })
		tones[i] = pilotTone(i, p.pt)
		packets[i] = rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, PayloadType: p.pt, SSRC: 1000 + uint32(i)}, Payload: tones[i]}
	}
	t.Logf("%d SIP calls established in %s", n, time.Since(start).Round(time.Millisecond))
	pilot.occupancy(t, n)
	first := pilot.peers[0]
	extra := &phone{sip: first.sip, audio: loopback(t), target: first.target, extension: first.extension, id: uuid.NewString(), pt: 8}
	extra.request(t, "INVITE", 486)
	t.Logf("call %d rejected with 486 (busy)", n+1)
	time.Sleep(150 * time.Millisecond)
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	t.Logf("heap at admission %.1f MiB, goroutines=%d", float64(memory.HeapAlloc)/(1<<20), runtime.NumGoroutine())
	recording.Store(true)
	pilot.timing.live.Store(true)
	var rawPacket [172]byte
	sent := time.Now()
	for seq := range frames {
		for i, p := range pilot.peers {
			// Simulate independent endpoint clocks. Each line is still sent
			// every 20 ms, staggered across the interval to avoid microbursts.
			if i%24 == 0 {
				target := sent.Add(time.Duration(seq)*20*time.Millisecond + time.Duration(i)*20*time.Millisecond/time.Duration(n))
				if wait := time.Until(target); wait > 0 {
					time.Sleep(wait)
				}
			}
			packet := &packets[i]
			// Each pair alternates speakers every second. Each endpoint
			// sends real G.711 RTP every 20 ms, even during digital mute.
			if alternating {
				packet.Payload = tones[i]
				if (seq+(i/2)%100)/50%2 != i%2 {
					packet.Payload = mute[i%2]
				}
			}
			packet.SequenceNumber = uint16(seq + 1)
			packet.Timestamp = uint32(seq) * frameSamples
			packet.Marker = seq == 0
			size, err := packet.MarshalTo(rawPacket[:])
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.audio.WriteToUDP(rawPacket[:size], p.audioDest)
			if err != nil {
				t.Fatal(err)
			}
		}
		if wait := time.Until(sent.Add(time.Duration(seq+1) * 20 * time.Millisecond)); wait > 0 {
			time.Sleep(wait)
		}
	}
	duration := time.Since(sent)
	pilot.timing.live.Store(false)
	time.Sleep(400 * time.Millisecond)
	recording.Store(false)
	pilot.timing.report(t, n, frames)
	for _, p := range pilot.peers {
		check(t, p.audio.SetReadDeadline(time.Now()))
	}
	readers.Wait()
	var total, verified, channels int
	counts := make([]int, n)
	for i, capture := range captures {
		check(t, capture.err)
		total += len(capture.frames)
		counts[i] = capture.verified(i, pilot.peers[i].pt)
		verified += counts[i]
		if counts[i] > 0 {
			channels++
		}
	}
	sort.Ints(counts)
	t.Logf("alternating=%t, %d active tones sent", alternating, n*tonesPerLine)
	t.Logf("live RTP %.3f s, target %.3f s, %d sent, %d received incl. silence and drain, %d verified remote tone packets (%.2f%%), %d/%d directions, min=%d median=%d max=%d of %d",
		duration.Seconds(), float64(frames)/50, n*frames, total, verified, float64(verified)*100/float64(n*tonesPerLine), channels, n, counts[0], counts[n/2], counts[n-1], tonesPerLine)
	pilot.occupancy(t, n)
	for _, p := range pilot.peers {
		p.request(t, "BYE", 200)
	}
	pilot.occupancy(t, 0)
	if duration > time.Duration(frames)*22*time.Millisecond || counts[0]*100 < tonesPerLine*80 || verified*100 < n*tonesPerLine*95 {
		t.Fatal("insufficient real-time delivery")
	}
}

func TestSIPLineReuse(t *testing.T) {
	pilot := makePilot(t, 2)
	a, b := pilot.peers[0], pilot.peers[1]
	a.connect(t)
	b.connect(t)
	pilot.occupancy(t, 2)
	a.request(t, "BYE", 200)
	pilot.occupancy(t, 1)
	// A malformed offer must relinquish the only spare line. The call
	// using the other line must stay connected through both attempts.
	retry := &phone{sip: a.sip, audio: loopback(t), target: a.target, extension: a.extension, id: uuid.NewString(), pt: 8}
	retry.requestSDP(t, "INVITE", 488, "invalid")
	pilot.occupancy(t, 1)
	retry.id = uuid.NewString()
	retry.connect(t)
	pilot.occupancy(t, 2)
	b.request(t, "BYE", 200)
	retry.request(t, "BYE", 200)
	pilot.occupancy(t, 0)
}

func TestSIPDigitalSilence(t *testing.T) {
	for _, pt := range []uint8{0, 8} {
		for code := range 256 {
			value := byte(code)
			decoded := g711.DecodeUlawFrame(value)
			if pt == 8 {
				decoded = g711.DecodeAlawFrame(value)
			}
			want := decoded == 0 || pt == 8 && (decoded == 8 || decoded == -8)
			data := bytes.Repeat([]byte{g711.EncodeUlawFrame(0)}, frameSamples)
			if pt == 8 {
				data = bytes.Repeat([]byte{g711.EncodeAlawFrame(0)}, frameSamples)
			}
			data[len(data)-1] = value
			if digitalSilence(pt, data) != want {
				t.Fatalf("G.711 payload type %d value %d (PCM %d) silence should be %t", pt, code, decoded, want)
			}
		}
	}
}
