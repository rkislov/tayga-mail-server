// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestLiveDeltaInterrupted(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	id, room, sid, other := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	parent := t.TempDir()
	must(os.Chmod(parent, 0700))
	dir := filepath.Join(parent, liveFolder)
	must(os.Mkdir(dir, 0700))
	dest := filepath.Join(dir, id)
	must(os.Mkdir(dest, 0700))
	d, e := os.OpenRoot(dest)
	must(e)
	defer d.Close()
	n := &Node{ctx: t.Context(), live: &liveArchive{dir: dir}}
	src, e := os.OpenRoot(t.TempDir())
	must(e)
	defer src.Close()
	pcm := bytes.Repeat([]byte{22, 33}, 96000+22)
	name := "mic-" + sid + ".wav"
	newName := "mic-" + other + ".wav"
	must(src.WriteFile(name, pcm, 0600))
	must(src.WriteFile(newName, pcm, 0600))
	snap := savedCapture{ID: id, Room: room, Started: time.Now(), Duration: time.Second,
		Command: meetingmedia.RecordingCommand{GroupID: id, Part: 1, StartedMS: time.Now().UnixMilli(), Action: "start", Owner: sid, Layout: "grid", Screen: "combined", Scope: meetingmedia.ArchiveScope("test", "owner", room)}, Audio: map[string]int64{sid: 48000}}
	var prior []byte
	encode := func(length int) ([]byte, []byte) {
		t.Helper()
		spans, err := liveDelta(prior, snap)
		must(err)
		data, err := json.Marshal(snap)
		must(err)
		var wire bytes.Buffer
		must(writeLive(&wire, src, spans, data))
		if wire.Len() != length+len(data)+36 {
			t.Fatalf("expected %d raw bytes, got %d", length, wire.Len()-len(data)-36)
		}
		return data, wire.Bytes()
	}
	first, wire := encode(96044)
	digest, e := n.receiveLive(t.Context(), d, id, nil, bytes.NewReader(wire))
	must(e)
	if digest != replicaDigest(first) {
		t.Fatal("wrong receipt")
	}
	prior = first
	snap.Duration = 2 * time.Second
	snap.Audio[sid] = 96000
	snap.Audio[other] = 48000
	_, wire = encode(96000 + 96044)
	damaged := bytes.Clone(wire)
	damaged[len(damaged)-1] ^= 1
	for _, bad := range [][]byte{wire[:len(wire)/3], damaged, append(bytes.Clone(wire), 1)} {
		if _, err := n.receiveLive(t.Context(), d, id, prior, bytes.NewReader(bad)); err == nil {
			t.Fatal("corrupt upload committed")
		}
		if !bytes.Equal(readMetadata(d, checkpointName, maxLiveIndex), prior) {
			t.Fatal("previous checkpoint overwritten")
		}
	}
	var ack savedCapture
	must(json.Unmarshal(prior, &ack))
	must(quarantineUnconfirmed(d, ack))
	if _, err := d.Stat(newName); !os.IsNotExist(err) {
		t.Fatal("unconfirmed track exposed")
	}
	// Next upload only needs one more second from the confirmed microphone.
	delete(snap.Audio, other)
	second, wire := encode(96000)
	_, e = n.receiveLive(t.Context(), d, id, first, bytes.NewReader(wire))
	must(e)
	got, e := d.ReadFile(name)
	must(e)
	if !bytes.Equal(got, pcm) || !bytes.Equal(readMetadata(d, checkpointName, maxLiveIndex), second) {
		t.Fatal("resume did not preserve PCM")
	}
	if _, err := liveDelta(second, ack); err == nil {
		t.Fatal("rewind accepted")
	}
	snap.Command.Scope = meetingmedia.ArchiveScope("test", "another", room)
	if _, err := liveDelta(second, snap); err == nil {
		t.Fatal("owner changed")
	}
	must(storeMetadata(dest, liveSite, []byte("east")))
	if QueueLiveRecovery(parent, "west", id) == nil || QueueLiveRecovery(parent, "east", "../"+id) == nil {
		t.Fatal("mismatched operator seal")
	}
	must(QueueLiveRecovery(parent, "east", id))
	if string(readMetadata(d, liveSeal, 36)) != id {
		t.Fatal("missing recovery intent")
	}
	t.Log("96,044 bytes then 96,000 new bytes, corrupt and incomplete updates rejected, unconfirmed mic kept private")
}

func TestLiveArchivePair(t *testing.T) {
	if _, err := openLiveArchive(Options{RecordLiveReplica: true}); err == nil {
		t.Fatal("unpaired standby")
	}
	dir := t.TempDir()
	live, err := openLiveArchive(Options{RecordLiveReplica: true, RecordDir: dir, RecordReplicaURL: "https://example.test"})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	n := &Node{ctx: t.Context(), token: "test", replica: &replicaLink{local: "b", remote: "a"}, live: live, recorder: &recordStore{dir: dir}}
	if err = os.Mkdir(filepath.Join(live.dir, id), 0700); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		token, site, retention string
		want                   int
	}{
		{"invalid", "a", "0s", 401}, {"test", "c", "0s", 404}, {"test", "a", "1h0m0s", 409}, {"test", "a", "0s", 200},
	} {
		req := httptest.NewRequest(http.MethodGet, "https://b"+livePrefix+id, nil)
		req.Header.Set("Authorization", "Bearer "+test.token)
		req.Header.Set(siteHeader, test.site)
		req.Header.Set(targetHeader, "b")
		req.Header.Set("X-Tayga-Archive-Retention", test.retention)
		w := httptest.NewRecorder()
		n.ServeHTTP(w, req)
		if w.Code != test.want || w.Code == 200 && w.Header().Get(digestHeader) != replicaDigest(nil) {
			t.Fatal(test, w.Code)
		}
	}
}

// The normal offline suite denies all networking. This scenario uses an
// additional loopback TLS connection to exercise the receiver before ASR.
func TestLiveArchiveSpeechRecovery(t *testing.T) {
	fixtures := os.Getenv("TAYGA_TEST_SPEECH_FIXTURES")
	tool, model := os.Getenv("TAYGA_TEST_SPEECH"), os.Getenv("TAYGA_TEST_SPEECH_MODEL")
	if tool == "" || model == "" || fixtures == "" {
		t.Skip("requires speech fixtures, FFmpeg and offline model")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	opts := Options{RecordDir: filepath.Join(t.TempDir(), "standby"), RecordHeight: 360, RecordFFmpeg: os.Getenv("TAYGA_TEST_FFMPEG"), RecordSpeech: tool, RecordSpeechModel: model, RecordAudio: "aac", RecordLiveReplica: true, RecordReplicaURL: "https://east.test"}
	store, err := openRecordStore(opts)
	must(err)
	defer store.Close()
	store.jobs.Wait()
	live, err := openLiveArchive(opts)
	must(err)
	const token = "test-local-only-restore"
	dst := &Node{ctx: t.Context(), recorder: store, token: token, live: live, replica: &replicaLink{local: "west", remote: "east"}}
	srv := httptest.NewTLSServer(dst)
	defer srv.Close()
	source := t.TempDir()
	from := &Node{ctx: t.Context(), recorder: &recordStore{dir: source}, token: token, http: srv.Client(), replica: &replicaLink{local: "east", remote: "west", url: srv.URL}}
	id, room, sid := uuid.NewString(), uuid.NewString(), uuid.NewString()
	scope := meetingmedia.ArchiveScope("org", "owner", room)
	path := filepath.Join(source, id)
	must(os.Mkdir(path, 0700))
	start := time.Now().UTC().Add(-10 * time.Second)
	snap := savedCapture{ID: id, Room: room, Started: start, Audio: map[string]int64{}, Command: meetingmedia.RecordingCommand{
		Action: "start", Scope: scope, Owner: sid, Layout: "grid", Screen: "combined", GroupID: id, Part: 1, StartedMS: start.UnixMilli(),
	}}
	pcm, err := os.ReadFile(filepath.Join(fixtures, "goal.pcm"))
	must(err)
	wav := make([]byte, 44+2*8*speechRate)
	copy(wav[44:], pcm)
	must(os.WriteFile(filepath.Join(path, "mic-"+sid+".wav"), wav, 0600))
	for _, seconds := range []int64{1, 8} {
		snap.Duration = time.Duration(seconds) * time.Second
		snap.Audio[sid] = seconds * speechRate
		must(from.sendLive(t.Context(), snap))
	}
	must(os.Rename(source, source+"-offline"))
	defer func() { must(os.Rename(source+"-offline", source)) }()
	root, err := os.OpenRoot(live.dir)
	must(err)
	defer root.Close()
	dst.checkStandby()
	if _, ok := listArchivePart(root, room, scope, id); ok {
		t.Fatal("unsealed capture became public")
	}
	must(QueueLiveRecovery(opts.RecordDir, "east", id))
	dst.checkStandby()
	part, ok := listArchivePart(root, room, scope, id)
	if !ok || !part.Recovered || part.DurationMS != 8000 || len(part.Files) != 5 {
		t.Fatal("incomplete recovered archive", part)
	}
	for _, doc := range []string{"minutes.txt", "transcript.txt"} {
		payload, e := root.ReadFile(filepath.Join(id, doc))
		must(e)
		if !bytes.Contains(payload, []byte("качество звука")) {
			t.Fatal("missing spoken phrase", doc)
		}
	}
	if _, ok := listArchivePart(root, room, meetingmedia.ArchiveScope("org", "other", room), id); ok {
		t.Fatal("incorrect owner")
	}
	t.Log("two TLS commits, source unavailable, operator seal, 8 s recovered as MP4, mix, mic, offline Russian transcript and minutes")
}
