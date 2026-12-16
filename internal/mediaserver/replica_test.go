// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestRecordReplicaConfiguration(t *testing.T) {
	for _, o := range []Options{
		{RecordSite: "a"},
		{RecordDir: "/data", RecordSite: "a", RecordReplicaSite: "a", RecordReplicaURL: "https://peer.example"},
		{RecordDir: "/data", RecordSite: "a", RecordReplicaSite: "b", RecordReplicaURL: "http://peer.example"},
		{RecordDir: "/data", RecordSite: "a", RecordReplicaSite: "b", RecordReplicaURL: "https://peer.example/path"},
		{RecordDir: "/data", RecordSite: "a", RecordReplicaSite: "../b", RecordReplicaURL: "https://peer.example"},
	} {
		if _, err := newReplicaLink(o); err == nil {
			t.Fatalf("invalid options accepted: %+v", o)
		}
	}
}

func TestRecordingReplica(t *testing.T) {
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	if ff == "" {
		t.Skip("requires FFmpeg")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	wait := func(check func() bool) {
		t.Helper()
		until := time.Now().Add(8 * time.Second)
		for !check() {
			if time.Now().After(until) {
				t.Fatal("replication timeout")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	const token = "test-private-replication-token-for-sfu"
	var servers [2]*httptest.Server
	var slots [2]atomic.Pointer[Node]
	var blocked atomic.Bool
	var corrupt atomic.Bool
	var rejected atomic.Int32
	blocked.Store(true)
	var cert []byte
	for i := range servers {
		servers[i] = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := slots[i].Load()
			if n == nil || i == 1 && blocked.Load() {
				w.WriteHeader(503)
				return
			}
			if i == 1 && r.Method == http.MethodPut && corrupt.Load() {
				b, err := io.ReadAll(r.Body)
				if err != nil || len(b) == 0 {
					w.WriteHeader(400)
					return
				}
				b[len(b)-1] ^= 1
				r.Body = io.NopCloser(bytes.NewReader(b))
				rr := httptest.NewRecorder()
				n.ServeHTTP(rr, r)
				if rr.Code == 422 {
					rejected.Add(1)
				}
				w.Header().Set(siteHeader, "b")
				w.WriteHeader(rr.Code)
				return
			}
			n.ServeHTTP(w, r)
		}))
		defer servers[i].Close()
		cert = append(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: servers[i].Certificate().Raw})...)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	must(os.WriteFile(ca, cert, 0600))
	sites := [2]string{"a", "b"}
	dirs := [2]string{filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "data")}
	start := func(i int) *Node {
		n, err := Start(t.Context(), Options{Token: token, Listen: "127.0.0.1:0", Capacity: 25, CAFile: ca, RecordSite: sites[i], RecordReplicaSite: sites[1-i], RecordReplicaURL: servers[1-i].URL, RecordFFmpeg: ff, RecordAudio: "aac", RecordHeight: 360, RecordDir: dirs[i]})
		must(err)
		slots[i].Store(n)
		t.Cleanup(n.Close)
		return n
	}
	a, b := start(0), start(1)
	room, id, mic := uuid.NewString(), uuid.NewString(), uuid.NewString()
	scope := meetingmedia.ArchiveScope("tenant", "owner", room)
	root := func(i int) *os.Root {
		r, e := os.OpenRoot(dirs[i])
		must(e)
		t.Cleanup(func() { r.Close() })
		return r
	}
	ra, rb := root(0), root(1)
	job := &recordJob{store: a.recorder, room: room, id: id, path: filepath.Join(dirs[0], id), started: time.Now().Add(-time.Second), command: meetingmedia.RecordingCommand{Layout: "grid", Screen: "combined", Scope: scope, Part: 1, GroupID: id}}
	must(os.Mkdir(job.path, 0700))
	f, err := os.OpenFile(filepath.Join(job.path, "mic-"+mic+".wav"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	must(err)
	must(completeWAV(f, 48000))
	writer := archiveWriter{job: job, duration: time.Second, microphones: map[string]*recordAudio{mic: {file: f, samples: 48000}}}
	must(writer.finalize())
	writer.closeStreams()
	writer.transcribed = true
	for _, doc := range []string{"transcript.txt", "minutes.txt"} {
		must(os.WriteFile(filepath.Join(job.path, doc), []byte("тест "+doc), 0600))
	}
	must(writer.publish(nil))
	if !writer.compressed || a.replicaStatus(ra, id) != "pending" {
		t.Fatal("expected pending AAC archive")
	}
	// The first site goes down while the destination is unavailable. The
	// restart must recover the outbox from disk without a live meeting.
	a.Close()
	corrupt.Store(true)
	blocked.Store(false)
	a = start(0)
	wait(func() bool { return rejected.Load() > 0 })
	if _, err := rb.Stat(id); !os.IsNotExist(err) {
		t.Fatal("corrupt upload was published")
	}
	if a.replicaStatus(ra, id) != "pending" {
		t.Fatal("incorrect receipt after corrupt upload")
	}
	corrupt.Store(false)
	a.recorder.wakeReplication()
	wait(func() bool { return a.replicaStatus(ra, id) == "verified" })
	if b.replicaStatus(rb, id) != "verified" {
		t.Fatal("unverified destination")
	}
	p, ok := listArchivePart(rb, room, scope, id)
	if !ok || len(p.Files) != 5 {
		t.Fatal("expected video, mix, microphone and two documents on peer", p)
	}
	for _, item := range p.Files {
		src, e := ra.ReadFile(filepath.Join(id, item.Name))
		must(e)
		dst, e := rb.ReadFile(filepath.Join(id, item.Name))
		must(e)
		if !bytes.Equal(src, dst) {
			t.Fatal("content mismatch", item.Name)
		}
		if strings.HasSuffix(item.Name, ".txt") {
			continue
		}
		if out, e := exec.Command(ff, "-v", "error", "-nostdin", "-xerror", "-i", filepath.Join(dirs[1], id, item.Name), "-f", "null", "-").CombinedOutput(); e != nil {
			t.Fatal(e, string(out))
		}
	}
	for _, name := range []string{"mix.wav", "mic-" + mic + ".wav", checkpointName, replicaAck} {
		if _, e := rb.Stat(filepath.Join(id, name)); !os.IsNotExist(e) {
			t.Fatal("leaked internal file", name)
		}
	}
	for _, dir := range dirs {
		entries, e := os.ReadDir(dir)
		must(e)
		if len(entries) != 1 || entries[0].Name() != id {
			t.Fatal("unexpected working file", entries)
		}
	}
	left, err := ra.Stat(filepath.Join(id, completeMarker))
	must(err)
	right, err := rb.Stat(filepath.Join(id, completeMarker))
	must(err)
	if !left.ModTime().Equal(right.ModTime()) {
		t.Fatal("retention timestamp changed")
	}
	// The second site can host a continuation and send it back. The
	// received first part must not be sent back as a local original.
	next := uuid.NewString()
	must(rb.Mkdir(next, 0700))
	for _, item := range p.Files {
		data, err := rb.ReadFile(filepath.Join(id, item.Name))
		must(err)
		must(rb.WriteFile(filepath.Join(next, item.Name), data, 0600))
	}
	m := writer.manifest("ready")
	m.ID, m.Part = next, 2
	meta, err := json.Marshal(m)
	must(err)
	must(rb.WriteFile(filepath.Join(next, "manifest.json"), meta, 0600))
	must(rb.WriteFile(filepath.Join(next, completeMarker), []byte(next), 0600))
	b.recorder.wakeReplication()
	wait(func() bool { return b.replicaStatus(rb, next) == "verified" })
	if part, ok := listArchivePart(ra, room, scope, next); !ok || part.GroupID != id || part.Part != 2 || len(part.Files) != 5 {
		t.Fatal("continuation missing on the first site", part)
	}
	if _, err := rb.Stat(filepath.Join(id, replicaAck)); !os.IsNotExist(err) {
		t.Fatal("replication loop")
	}
	t.Log("verified A to B for part 1 and B to A for part 2 of the same archive, without echo")
	a.Close()
	req, err := http.NewRequest(http.MethodGet, servers[1].URL+meetingmedia.Path+room+"/recordings/"+id+"/mix.m4a", nil)
	must(err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Range", "bytes=1-12")
	for _, user := range []string{"wrong", "owner"} {
		req.Header.Set(meetingmedia.ArchiveScopeHeader, meetingmedia.ArchiveScope("tenant", user, room))
		res, err := servers[1].Client().Do(req)
		must(err)
		data, e := io.ReadAll(res.Body)
		res.Body.Close()
		must(e)
		if user == "wrong" && res.StatusCode != 404 || user == "owner" && (res.StatusCode != 206 || len(data) != 12 || res.Header.Get("Content-Type") != "audio/mp4") {
			t.Fatal(user, res.StatusCode)
		}
	}
	for _, x := range []struct {
		site, key, retention string
		want                 int
	}{{"a", "bad", "0s", 401}, {"b", token, "0s", 404}, {"other", token, "0s", 404}, {"a", token, "24h", 409}, {"a", token, "0s", 200}} {
		probe, err := http.NewRequest(http.MethodHead, servers[1].URL+replicaPrefix+id, nil)
		must(err)
		probe.Header.Set("Authorization", "Bearer "+x.key)
		probe.Header.Set(siteHeader, x.site)
		probe.Header.Set(targetHeader, "b")
		probe.Header.Set("X-Tayga-Archive-Retention", x.retention)
		r, e := servers[1].Client().Do(probe)
		must(e)
		r.Body.Close()
		if r.StatusCode != x.want {
			t.Fatal(r.StatusCode, x.want)
		}
	}
	must(os.Truncate(filepath.Join(dirs[1], id, "conference.mp4"), 3))
	if _, ok := listArchivePart(rb, room, scope, id); ok || b.replicaStatus(rb, id) == "verified" {
		t.Fatal("truncated copy still published")
	}
	res, err := servers[1].Client().Do(req)
	must(err)
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatal("truncated part still served", res.StatusCode)
	}
	t.Log("damaged replica removed from list, downloads refused")
	t.Log("two private roots, reciprocal HTTPS, offline peer and sender restart, damaged payload rejected; SHA-256 confirmed for MP4 + mix + mic AAC + two documents, all 3 media files decoded, source down, owner Range 206, other owner 404, retention preserved")
}

func TestReplicaIndexRejectsUnsafeFiles(t *testing.T) {
	id := uuid.NewString()
	m := archiveManifest{ID: id, GroupID: id, Part: 1, State: "ready", Scope: strings.Repeat("a", 64), Room: uuid.NewString(), Started: time.Now().Add(-time.Second), DurationMS: 1000, AudioFormat: "aac"}
	i := replicaIndex{Manifest: m, Completed: time.Now(), Files: []replicaFile{{"conference.mp4", 12, strings.Repeat("1", 64)}, {"mix.m4a", 12, strings.Repeat("2", 64)}}}
	if !i.valid(id, time.Now()) {
		t.Fatal("invalid fixture")
	}
	for _, name := range []string{"../mix.m4a", "mix.wav", "conference.mp4", "manifest.json", ".tayga-writer.lock", "mix.partial.m4a"} {
		i.Files[1].Name = name
		if i.valid(id, time.Now()) {
			t.Fatal("accepted", name)
		}
	}
	i.Files[1].Name = "mix.m4a"
	i.Files[0].Size = maxReplicaSize
	if i.valid(id, time.Now()) {
		t.Fatal("oversized bundle")
	}
	i.Files[0].Size = 12
	index, err := json.Marshal(i)
	if err != nil {
		t.Fatal(err)
	}
	s := &Node{ctx: t.Context(), recorder: &recordStore{dir: t.TempDir()}, replica: &replicaLink{remote: "b"}}
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(index)))
	buf.Write(index)
	buf.WriteString("cut")
	if _, err = s.receivePart(t.Context(), &buf, id); err == nil {
		t.Fatal("accepted truncated copy")
	}
	entries, e := os.ReadDir(s.recorder.dir)
	if e != nil || len(entries) != 0 {
		t.Fatal("truncated copy left on disk", entries, e)
	}
}
