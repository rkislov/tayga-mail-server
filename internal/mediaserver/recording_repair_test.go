// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestRecordingRepair(t *testing.T) {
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
	root := filepath.Join(t.TempDir(), "archive")
	opts := Options{RecordDir: root, RecordHeight: 360, RecordFFmpeg: ff}
	first, e := openRecordStore(opts)
	must(e)
	first.Close()
	id, room, session := uuid.NewString(), uuid.NewString(), uuid.NewString()
	path := filepath.Join(root, id)
	must(os.Mkdir(path, 0700))
	lock, e := acquireArchive(path)
	must(e)
	defer lock.Unlock()
	cmd := meetingmedia.RecordingCommand{Owner: session, GroupID: id, Part: 1, Automatic: true, StartedMS: time.Now().UnixMilli(), Scope: meetingmedia.ArchiveScope("org", "host", room), Action: "start", Layout: "grid", Screen: "combined"}
	j := &recordJob{store: first, id: id, room: room, path: path, command: cmd, started: time.Now()}
	video := &recordVideo{name: "camera-" + session + ".ivf"}
	for k := range 10 {
		must(video.append(path, []byte(windowCamera), time.Duration(k)*100*time.Millisecond))
	}
	mic, e := os.OpenFile(filepath.Join(path, "mic-"+session+".wav"), os.O_CREATE|os.O_RDWR, 0600)
	must(e)
	_, e = mic.WriteAt(make([]byte, 96000), 44)
	must(e)
	w := &archiveWriter{job: j, duration: time.Second, microphones: map[string]*recordAudio{session: {file: mic, samples: 48000}}, video: map[string]*recordVideo{"camera-" + session: video}}
	must(w.checkpoint())
	// Simulate process loss in mid-frame, before WAV/IVF headers were sealed.
	_, e = video.file.Write([]byte("torn packet"))
	must(e)
	_, e = mic.WriteAt([]byte("unsafe tail"), 96044)
	must(e)
	must(os.WriteFile(filepath.Join(path, "conference.partial.mp4"), []byte("partial"), 0600))
	concurrent, e := openRecordStore(opts)
	must(e)
	concurrent.jobs.Wait()
	concurrent.Close()
	if _, e = os.Stat(filepath.Join(path, "manifest.json")); !os.IsNotExist(e) {
		t.Fatal("a lock holder was interrupted")
	}
	w.closeStreams()
	must(lock.Unlock())
	start := func() {
		store, e := openRecordStore(opts)
		must(e)
		store.jobs.Wait()
		store.Close()
	}
	start()
	data, e := os.ReadFile(filepath.Join(path, "manifest.json"))
	must(e)
	var m archiveManifest
	must(json.Unmarshal(data, &m))
	if !m.Recovered || m.State != "ready" || m.DurationMS != 1000 || m.Scope != cmd.Scope || m.ID != id || m.Part != 1 {
		t.Fatal(m)
	}
	audio, e := os.ReadFile(filepath.Join(path, "mic-"+session+".wav"))
	must(e)
	if len(audio) != 96044 || string(audio[:4]) != "RIFF" {
		t.Fatal("mic was not repaired")
	}
	mp4 := filepath.Join(path, "conference.mp4")
	info, e := os.Stat(mp4)
	must(e)
	output, e := exec.CommandContext(t.Context(), ff, "-loglevel", "error", "-xerror", "-i", mp4, "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-").CombinedOutput()
	if e != nil {
		t.Fatal(e, string(output))
	}
	start()
	after, e := os.Stat(mp4)
	must(e)
	if after.ModTime() != info.ModTime() {
		t.Fatal("finished part rebuilt")
	}
	t.Log("recovered 10 complete VP8 frames + WAV after incomplete writes; active and completed archives left untouched")
}
