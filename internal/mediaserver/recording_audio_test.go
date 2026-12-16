// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestRecordingAudioPolicy(t *testing.T) {
	w := &archiveWriter{microphones: map[string]*recordAudio{}}
	for i := 1; i <= 6; i++ {
		id := uuid.NewString()
		w.microphones[id] = &recordAudio{}
		if w.audioRate("mix") != "48k" || i <= 4 && w.audioRate("mic-"+id) != "48k" || i > 4 && w.audioRate("mic-"+id) != "32k" {
			t.Fatal("unexpected archive audio rate", i)
		}
	}
	if _, err := openRecordStore(Options{RecordAudio: "bad"}); err == nil {
		t.Fatal("invalid codec accepted")
	}
	id := uuid.NewString()
	for _, name := range []string{"mix.m4a", "mic-" + id + ".m4a", "mix.wav", "mic-" + id + ".wav"} {
		if !meetingmedia.ArchiveFileName(name) {
			t.Fatal("audio rejected", name)
		}
	}
	for _, name := range []string{"../mix.m4a", "mix.partial.m4a", "mic-" + id + ".m4a.bak", "mic-" + uuid.Nil.String() + ".m4a", "mic-test.m4a", "mic-" + id + ".partial.m4a", "file.m4a"} {
		if meetingmedia.ArchiveFileName(name) {
			t.Fatal("invalid name accepted", name)
		}
	}
	for _, format := range []string{"", "wav", "aac"} {
		m := archiveManifest{AudioFormat: format}
		if m.allowsFile("mix.wav") != (format != "aac") || m.allowsFile("mix.m4a") != (format == "aac") || !m.allowsFile("conference.mp4") {
			t.Fatal(format)
		}
	}
}

func TestRecordingAudioDamagedInput(t *testing.T) {
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	if ff == "" {
		t.Skip("requires FFmpeg")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "mix.wav")
	bad := bytes.Repeat([]byte{0x42}, 96044)
	if err := os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	w := &archiveWriter{job: &recordJob{store: &recordStore{ffmpeg: ff}, path: dir}, duration: time.Second}
	if err := w.compressTracks(); err == nil {
		t.Fatal("broken input was accepted")
	}
	original, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(original, bad) {
		t.Fatal("source lost")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal("output survived failed encoding")
	}
}

func TestRecordingAudioCompression(t *testing.T) {
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	if ff == "" {
		t.Skip("requires FFmpeg")
	}
	for _, mode := range []string{"aac", "wav", "fallback", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			format := "aac"
			if mode == "wav" {
				format = "wav"
			}
			base := filepath.Join(t.TempDir(), "archive")
			opts := Options{RecordDir: base, RecordHeight: 360, RecordFFmpeg: ff, RecordAudio: format}
			store, err := openRecordStore(opts)
			must(err)
			defer store.Close()
			store.jobs.Wait()
			root, err := os.OpenRoot(base)
			must(err)
			defer root.Close()
			id, room := uuid.NewString(), uuid.NewString()
			sids := []string{uuid.NewString(), uuid.NewString()}
			slices.Sort(sids)
			cmd := meetingmedia.RecordingCommand{Owner: sids[0], Scope: meetingmedia.ArchiveScope("org", "owner", room), Action: "start", Layout: "grid", Screen: "combined", GroupID: id, Part: 1, StartedMS: time.Now().UnixMilli()}
			path := filepath.Join(base, id)
			must(os.Mkdir(path, 0700))
			j := &recordJob{store: store, room: room, id: id, command: cmd, path: path, started: time.Now()}
			w := &archiveWriter{job: j, duration: time.Second, microphones: map[string]*recordAudio{}}
			defer w.closeStreams()
			for i, sid := range sids {
				f, e := os.OpenFile(filepath.Join(path, "mic-"+sid+".wav"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
				must(e)
				w.microphones[sid] = &recordAudio{file: f, samples: 48000}
				var pcm [96000]byte
				for n := range 48000 {
					x := math.Sin(2 * math.Pi * float64(500+i*800) * float64(n) / 48000)
					binary.LittleEndian.PutUint16(pcm[2*n:], uint16(int16(7000*x)))
				}
				_, e = f.WriteAt(pcm[:], 44)
				must(e)
			}
			must(w.checkpoint())
			if mode == "recovery" {
				w.closeStreams()
				for _, file := range []string{"mix.m4a", "mic-" + sids[0] + ".partial.m4a", "mix.wav", "conference.mp4"} {
					must(os.WriteFile(filepath.Join(path, file), []byte("torn output"), 0600))
				}
				store.recoverArchives()
			} else {
				if mode == "fallback" {
					// The second microphone cannot be written. The first
					// and mixed M4As must be rolled back together.
					must(os.WriteFile(filepath.Join(path, "mic-"+sids[1]+".partial.m4a"), []byte("unexpected"), 0600))
				}
				must(w.finalize())
				w.closeStreams()
				if _, ok := listArchivePart(root, room, cmd.Scope, id); ok {
					t.Fatal("uncommitted archive visible")
				}
				for _, name := range w.audioTracks() {
					if _, err := os.Stat(filepath.Join(path, name+".wav")); err != nil {
						t.Fatalf("source removed before publication: %s", name)
					}
				}
				must(w.publish(nil))
			}
			raw, e := os.ReadFile(filepath.Join(path, "manifest.json"))
			must(e)
			var m archiveManifest
			must(json.Unmarshal(raw, &m))
			want := "aac"
			if mode == "fallback" || mode == "wav" {
				want = "wav"
			}
			if m.State != "ready" || m.AudioFormat != want || m.AudioFallback != (mode == "fallback") || m.Recovered != (mode == "recovery") || m.Microphones != 2 {
				t.Fatalf("unexpected manifest: %+v", m)
			}
			list, ok := listArchivePart(root, room, cmd.Scope, id)
			if !ok || len(list.Files) != 4 {
				t.Fatalf("invalid files: %v", list.Files)
			}
			ext, other := ".m4a", ".wav"
			if want == "wav" {
				ext, other = other, ext
			}
			for i, name := range w.audioTracks() {
				if _, e := os.Lstat(filepath.Join(path, name+other)); !os.IsNotExist(e) {
					t.Fatalf("duplicate %s", name)
				}
				input := filepath.Join(path, name+ext)
				info, e := os.Stat(input)
				must(e)
				if info.Mode().Perm() != 0600 || (want == "aac" && info.Size() >= 96044) {
					t.Fatal(info)
				}
				data, e := exec.CommandContext(t.Context(), ff, "-nostdin", "-loglevel", "error", "-xerror", "-i", input, "-map", "0:a:0", "-f", "s16le", "pipe:1").Output()
				must(e)
				if len(data) < 95948 || len(data) > 98092 {
					t.Fatalf("wrong length %d", len(data))
				}
				var segment [4800]int16
				for n := range segment {
					segment[n] = int16(binary.LittleEndian.Uint16(data[48000+n*2:]))
				}
				a, b := toneAmplitude(segment[:], 500), toneAmplitude(segment[:], 1300)
				if (i != 2 && a < 2000) || (i != 1 && b < 2000) || (i == 1 && b > 500) || (i == 2 && a > 500) {
					t.Fatalf("track %d wrong tone %.1f/%.1f", i, a, b)
				}
				t.Logf("%s track %d: %d bytes, decoded tones 500/1300 Hz: %.0f/%.0f", want, i, info.Size(), a, b)
			}
			// A stale source from the interval between publication and
			// cleanup must neither appear in the list nor be downloadable.
			must(os.WriteFile(filepath.Join(path, "mix"+other), []byte("stale"), 0600))
			if list, ok := listArchivePart(root, room, cmd.Scope, id); !ok || len(list.Files) != 4 {
				t.Fatal("duplicate audio visible")
			}
			node := &Node{recorder: store}
			for suffix, status := range map[string]int{ext: 206, other: 404} {
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.Header.Set(meetingmedia.ArchiveScopeHeader, cmd.Scope)
				req.Header.Set("Range", "bytes=0-8")
				resp := httptest.NewRecorder()
				node.serveArchive(resp, req, room, []string{id, "mix" + suffix})
				if resp.Code != status {
					t.Fatalf("download %s: %d", suffix, resp.Code)
				}
				if status == http.StatusPartialContent && resp.Header().Get("Content-Type") != meetingmedia.ArchiveContentType("mix"+suffix) {
					t.Fatal("incorrect audio content type")
				}
			}
			if want == "aac" {
				must(w.checkpoint())
				store.recoverArchives()
				if _, e := os.Lstat(filepath.Join(path, "mix.wav")); !os.IsNotExist(e) {
					t.Fatal("uncommitted source survived cleanup")
				}
			}
		})
	}
}
