// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestRecordingSpeechDecodeBudget(t *testing.T) {
	// Three simultaneous microphones incur serial ASR work. After a
	// checkpoint 12 + 8 + 5 windows are still to be decoded.
	tracks := map[string]int64{"a": 30 * speechWindow, "b": 30 * speechWindow, "c": 30 * speechWindow}
	p := speechProgress{offsets: map[string]int64{"a": 18 * speechWindow, "b": 22 * speechWindow, "c": 25 * speechWindow}}
	if got := p.decodeBudget(tracks); got != 750*time.Second {
		t.Fatal("lost overlapping microphone time", got)
	}
	p.offsets["a"] = tracks["a"]
	if got := p.decodeBudget(tracks); got != 390*time.Second {
		t.Fatal("charged a finished microphone", got)
	}
	p.offsets["b"] = tracks["b"] - 1
	if got := p.decodeBudget(tracks); got != 180*time.Second {
		t.Fatal("lost partial window", got)
	}
	p.offsets = nil
	if got := p.decodeBudget(tracks); got != maxSpeechDecode {
		t.Fatal("unbounded 15-minute archive with no checkpoints", got)
	}
	if got := p.decodeBudget(map[string]int64{"a": 1}); got <= 2*speechAttempt+time.Second {
		t.Fatal("not enough time for a decoder retry", got)
	}
	if speechDocumentsLimit < 2*time.Minute+45*time.Second || maxSpeechDecode+speechDocumentsLimit > 25*time.Minute {
		t.Fatal("missing minutes reserve or unbounded final pass")
	}
}

func TestRecordingSpeechBoundary(t *testing.T) {
	first := 389 * speechRate
	to := 420 * speechRate
	last := to + speechOverlap
	pcm := make([]byte, 2*(last-first))
	if got := speechBoundary(pcm, first, last, to); got != to {
		t.Fatal("moved a quiet boundary", got)
	}
	// A phrase begins at 419 s and continues past the 420 s cut.
	for i := 2 * (419*speechRate - first); i < int64(len(pcm)); i++ {
		pcm[i] = 1
	}
	if got := speechBoundary(pcm, first, last, to); got != 418*speechRate {
		t.Fatal("split a sentence", got)
	}
	if got := speechBoundary(bytes.Repeat([]byte{1}, len(pcm)), first, last, to); got != to {
		t.Fatal("continuous speech lost progress", got)
	}
}

func TestRecordingSpeechResume(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires /bin/sh")
	}
	dir := t.TempDir()
	id := uuid.NewString()
	tool := filepath.Join(dir, "recognizer")
	// Fail twice on the second window, after writing partial output. The
	// archive must only commit that window once, during finalization.
	script := `#!/bin/sh
cat >/dev/null
echo x >> attempts
case $(wc -l < attempts | tr -d ' ') in
1) echo '[{"word":"решили начать испытания","start":1,"end":2}]' ;;
2|3) echo '[{"word":"leak","start":4,"end":5}]'; echo secret >&2; exit 75 ;;
4) echo '[{"word":"поручаю подготовить отчёт","start":4,"end":5}]' ;;
*) exit 12 ;;
esac
`
	if err := os.WriteFile(tool, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	const samples = 61 * speechRate
	wav := make([]byte, 44+2*samples)
	wav[44+2*speechRate], wav[44+2*33*speechRate] = 100, 100
	if err := os.WriteFile(filepath.Join(dir, "mic-"+id+".wav"), wav, 0600); err != nil {
		t.Fatal(err)
	}
	w := archiveWriter{
		job:         &recordJob{path: dir, store: &recordStore{speech: tool, speechModel: dir}},
		microphones: map[string]*recordAudio{id: {samples: samples}},
		duration:    61 * time.Second,
	}
	p := w.speechState()
	short, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := p.consume(short, w.speechSnapshot(), false); err != nil || p.offsets[id] != 0 {
		t.Fatal("started a decoder without checkpoint budget", err)
	}
	w.checkpointSpeech()
	<-p.done
	if !errors.Is(p.err, errSpeechEngine) || !strings.Contains(p.err.Error(), "75") || strings.Contains(p.err.Error(), "secret") {
		t.Fatal("unexpected checkpoint error", p.err)
	}
	if p.offsets[id] != speechWindow || len(p.lines) != 1 {
		t.Fatal("partially committed failed chunk", p.offsets, p.lines)
	}
	if err := w.transcribe(); err != nil {
		t.Fatal(err)
	}
	if p.offsets[id] != samples || len(p.lines) != 2 || p.lines[1].start != 33000 {
		t.Fatal("resumed at incorrect offset", p.offsets, p.lines)
	}
	for _, file := range []string{"transcript.txt", "minutes.txt"} {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || strings.Contains(string(data), "leak") || !strings.Contains(string(data), "решили начать испытания") ||
			!strings.Contains(string(data), "поручаю подготовить отчёт") {
			t.Fatalf("incorrect %s: %v, %s", file, err, data)
		}
	}
}

func TestRecordingSpeechTimeoutAndCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires /bin/sh")
	}
	p := speechProgress{dir: t.TempDir(), tool: "/bin/sh", model: "-s"}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := p.recognize(ctx, []byte("exec sleep 5\n"))
	if !errors.Is(err, context.DeadlineExceeded) || !retryableSpeech(err) {
		t.Fatal("deadline lost", err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	_, err = p.recognize(ctx, nil)
	if !errors.Is(err, context.Canceled) || retryableSpeech(err) {
		t.Fatal("cancellation lost", err)
	}
}

func TestRecordingSpeechLimits(t *testing.T) {
	dir := t.TempDir()
	cmd, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if validateSpeech("", "") != nil || validateSpeech(cmd, dir) != nil || validateSpeech("relative", dir) == nil || validateSpeech(cmd, "") == nil || validateSpeech(dir, dir) == nil {
		t.Fatal("invalid recognition config")
	}
	var p speechProgress
	for _, word := range []speechWord{{"hello\nworld", 0, 1}, {"\u202e", 0, 1}, {"test", -2, 1}, {"test", 0, 34}, {"test", 1, 0}} {
		if p.appendWords("mic", 0, speechWindow, 0, speechWindow, []speechWord{word}) == nil {
			t.Fatal("invalid word accepted")
		}
	}
	if e := p.appendWords("mic", 0, speechWindow+speechOverlap, 0, speechWindow, []speechWord{{"до", 29, 29.3}, {"после", 30, 30.4}}); e != nil {
		t.Fatal(e)
	}
	if e := p.appendWords("mic", speechWindow-speechOverlap, speechWindow*2, speechWindow, speechWindow*2, []speechWord{{"до", 0, .3}, {"после", 1, 1.4}}); e != nil {
		t.Fatal(e)
	}
	if len(p.lines) != 2 || p.lines[0].text != "до" || p.lines[1].text != "после" || p.lines[1].start != 30000 {
		t.Fatal(p.lines)
	}
	var out speechOutput
	if _, e := out.Write(make([]byte, 256<<10+1)); e == nil {
		t.Fatal("unbounded output")
	}
}

func TestRecordingSpeechMinutes(t *testing.T) {
	id := uuid.NewString()
	job := &recordJob{room: uuid.NewString(), started: time.Now()}
	text, minutes := speechDocuments(job, nil)
	if !strings.Contains(minutes, "не обнаружено") || !strings.Contains(text, "не обнаружено") {
		t.Fatal("empty track invented content")
	}
	var lines []speechLine
	for i, phrase := range []string{"наша цель проверить звук", "обсудим запуск", "когда будет готов отчёт", "решили провести проверку", "поручаю подготовить отчёт", "не решили запускать сегодня"} {
		lines = append(lines, speechLine{int64(i * 1000), int64(i*1000 + 700), id, phrase})
	}
	text, minutes = speechDocuments(job, lines)
	for i, section := range minuteSections {
		if !strings.Contains(minutes, section.title+"\n• "+lines[i].text) {
			t.Fatal(section.title, minutes)
		}
	}
	_, long := speechDocuments(job, append(lines, lines...))
	if !strings.Contains(long, "Краткая сводка") || !strings.Contains(long, lines[3].text) {
		t.Fatal("missing summary")
	}
	if !strings.Contains(text, "00:00:05.000") || !strings.Contains(text, lines[5].text) || strings.Contains(minutes, lines[5].text) {
		t.Fatal("unconfirmed decision was promoted")
	}
}

func TestRecordingSpeechEngineFailure(t *testing.T) {
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	if ff == "" {
		t.Skip("requires FFmpeg")
	}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, uuid.NewString())
	must(os.Mkdir(path, 0700))
	id := uuid.NewString()
	mic, err := os.OpenFile(filepath.Join(path, "mic-"+id+".wav"), os.O_CREATE|os.O_RDWR, 0600)
	must(err)
	_, err = mic.WriteAt([]byte{1, 1}, 44)
	must(err)
	// The configured processor is deliberately unavailable at run time.
	s := &recordStore{dir: dir, ffmpeg: ff, speech: filepath.Join(dir, "missing"), speechModel: dir, width: 640, height: 360, kbps: 700}
	w := &archiveWriter{job: &recordJob{path: path, id: filepath.Base(path), store: s}, duration: time.Second, microphones: map[string]*recordAudio{id: {file: mic, samples: 1}}}
	defer w.closeStreams()
	must(w.finalize())
	if w.transcribed {
		t.Fatal("speech engine failure ignored")
	}
	for _, name := range []string{"transcript.txt", "minutes.txt"} {
		if _, err = os.Stat(filepath.Join(path, name)); !os.IsNotExist(err) {
			t.Fatal("documents leaked after ASR failure")
		}
	}
	if info, err := os.Stat(filepath.Join(path, "conference.mp4")); err != nil || info.Size() < 1 {
		t.Fatal("ASR failure lost video")
	}
}

// Test fixtures contain generated speech only. See docs/meeting-speech.md.
func TestRecordingSpeechOffline(t *testing.T) {
	fixtures := os.Getenv("TAYGA_TEST_SPEECH_FIXTURES")
	tool, model := os.Getenv("TAYGA_TEST_SPEECH"), os.Getenv("TAYGA_TEST_SPEECH_MODEL")
	if tool == "" || model == "" || fixtures == "" {
		t.Skip("set TAYGA_TEST_SPEECH, TAYGA_TEST_SPEECH_MODEL and TAYGA_TEST_SPEECH_FIXTURES")
	}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	base := filepath.Join(t.TempDir(), "archive")
	store, err := openRecordStore(Options{RecordDir: base, RecordHeight: 360, RecordFFmpeg: os.Getenv("TAYGA_TEST_FFMPEG"), RecordSpeech: tool, RecordSpeechModel: model, RecordAudio: "aac"})
	must(err)
	defer store.Close()
	store.jobs.Wait()
	id, room := uuid.NewString(), uuid.NewString()
	scope := meetingmedia.ArchiveScope("org", "owner", room)
	path := filepath.Join(base, id)
	must(os.Mkdir(path, 0700))
	started := time.Now().UTC().Add(-40 * time.Second)
	mics := []string{uuid.NewString(), uuid.NewString()}
	job := &recordJob{store: store, room: room, id: id, path: path, started: started, command: meetingmedia.RecordingCommand{
		Action: "start", Scope: scope, Owner: mics[0], Layout: "grid", Screen: "combined", GroupID: id, Part: 1, StartedMS: started.UnixMilli(),
	}}
	w := &archiveWriter{job: job, microphones: map[string]*recordAudio{}, duration: 32 * time.Second}
	defer w.closeStreams()
	for _, sid := range mics {
		f, e := os.OpenFile(filepath.Join(path, "mic-"+sid+".wav"), os.O_CREATE|os.O_RDWR, 0600)
		must(e)
		w.microphones[sid] = &recordAudio{file: f, samples: 32 * speechRate}
		must(f.Truncate(44 + 2*32*speechRate))
	}
	insert := func(file string, slot int, sec int64) {
		data, e := os.ReadFile(filepath.Join(fixtures, file+".pcm"))
		must(e)
		_, e = w.microphones[mics[slot]].file.WriteAt(data, 44+2*sec*speechRate)
		must(e)
	}
	insert("goal", 0, 0)
	insert("question", 1, 4)
	insert("topic", 0, 8)
	must(w.checkpoint())
	p := w.speechProgress
	if p == nil || p.done == nil {
		t.Fatal("no live processor")
	}
	// The capture writer can keep appending while completed ranges are read.
	insert("decision", 0, 33)
	insert("action", 1, 34)
	for _, mic := range w.microphones {
		mic.samples = 39 * speechRate
		must(mic.file.Truncate(44 + 2*mic.samples))
	}
	select {
	case <-p.done:
	case <-time.After(90 * time.Second):
		t.Fatal("live recognizer stalled")
	}
	if p.err != nil || p.offsets[mics[0]] != speechWindow || p.offsets[mics[1]] != speechWindow || len(p.lines) < 3 {
		t.Fatal("live speech", p.err, len(p.lines))
	}
	for _, name := range []string{"transcript.txt", "minutes.txt"} {
		if _, err = os.Stat(filepath.Join(path, name)); !os.IsNotExist(err) {
			t.Fatal("live draft published early")
		}
	}
	t.Log("30 seconds of two independent PCM microphones processed while recording, documents still private")
	w.duration = 39 * time.Second
	must(w.checkpoint())
	must(w.finalize())
	w.closeStreams()
	must(w.publish(nil))
	must(validateSpeech(tool, model))
	wantStarts := []int64{0, 4000, 8000, 33000, 34000}
	wantSource := []int{0, 1, 0, 0, 1}
	if len(p.lines) != 5 {
		t.Fatalf("expected 5 utterances, got %d", len(p.lines))
	}
	for i, l := range p.lines {
		mic, _, _ := strings.Cut(l.speaker, "#")
		if delta := l.start - wantStarts[i]; delta < -300 || delta > 300 || mic != mics[wantSource[i]] {
			t.Fatal("utterance assigned to wrong microphone or timestamp", i, l.start)
		}
	}
	root, err := os.OpenRoot(base)
	must(err)
	defer root.Close()
	part, ok := listArchivePart(root, room, scope, id)
	if !ok || len(part.Files) != 6 || !w.transcribed {
		t.Fatal("archive missing files", part)
	}
	node := &Node{recorder: store}
	for _, name := range []string{"transcript.txt", "minutes.txt"} {
		filePath := filepath.Join(path, name)
		data, e := os.ReadFile(filePath)
		must(e)
		info, e := os.Stat(filePath)
		must(e)
		if info.Mode().Perm() != 0600 {
			t.Fatal("document permissions")
		}
		text := string(data)
		for _, cue := range []string{"Микрофон 1", "Микрофон 2", "цель", "обсудим", "когда", "решили", "ответственный"} {
			if !strings.Contains(text, cue) {
				t.Fatalf("missing %q in %s\n%s", cue, name, text)
			}
		}
		for _, valid := range []bool{false, true} {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set(meetingmedia.ArchiveScopeHeader, scope)
			if !valid {
				req.Header.Set(meetingmedia.ArchiveScopeHeader, meetingmedia.ArchiveScope("org", "other", room))
			}
			res := httptest.NewRecorder()
			node.serveArchive(res, req, room, []string{id, name})
			if valid && (res.Code != 200 || res.Body.String() != text) || !valid && res.Code != 404 {
				t.Fatal("document authorization", name, res.Code)
			}
		}
		if out := os.Getenv("TAYGA_TEST_SPEECH_OUTPUT"); out != "" {
			must(os.WriteFile(filepath.Join(out, name), data, 0600))
		}
	}
	var m archiveManifest
	data, err := os.ReadFile(filepath.Join(path, "manifest.json"))
	must(err)
	must(json.Unmarshal(data, &m))
	if !m.Transcribed || m.AudioFormat != "aac" || m.State != "ready" {
		t.Fatal(m)
	}
	t.Log("Russian TTS on two microphones with timestamps within 300 ms, including overlapping speech, local ASR, 5 categories, MPEG-4 + mix + 2 AAC + 2 documents, owner 200 and incorrect owner 404")

	// Crash before finalization. Derive a fresh transcript from the committed
	// microphone data, ignoring stale draft documents left on disk.
	repairID := uuid.NewString()
	dir := filepath.Join(base, repairID)
	must(os.Mkdir(dir, 0700))
	command := job.command
	command.GroupID = repairID
	command.StartedMS = started.UnixMilli()
	saved := savedCapture{ID: repairID, Room: room, Command: command, Started: started, Duration: 5 * time.Second, Audio: map[string]int64{mics[0]: 5 * speechRate}}
	snap, err := json.Marshal(saved)
	must(err)
	must(storeMetadata(dir, checkpointName, snap))
	raw, err := os.ReadFile(filepath.Join(fixtures, "goal.pcm"))
	must(err)
	file, err := os.Create(filepath.Join(dir, "mic-"+mics[0]+".wav"))
	must(err)
	_, err = file.WriteAt(raw, 44)
	must(err)
	must(file.Truncate(44 + 2*5*speechRate))
	must(file.Close())
	for _, name := range []string{"transcript.txt", "minutes.txt"} {
		must(storeMetadata(dir, name, []byte("abandoned")))
	}
	recovered, err := os.OpenRoot(dir)
	must(err)
	defer recovered.Close()
	must(store.repair(recovered, repairID))
	for _, name := range []string{"transcript.txt", "minutes.txt"} {
		data, e := recovered.ReadFile(name)
		must(e)
		if strings.Contains(string(data), "abandoned") || !strings.Contains(string(data), "качество звука") {
			t.Fatal("draft not rebuilt", name)
		}
	}
	t.Log("recovered raw microphone and regenerated both documents after interrupted finalization")
}

func TestRecordingSpeechSilencePeak(t *testing.T) {
	// Little-endian samples -8, 8, 0. No decoder should start.
	pcm := bytes.Repeat([]byte{0xf8, 0xff, 8, 0, 0, 0}, 16000)
	var p speechProgress
	if err := p.chunk(t.Context(), pcm, "mic", 0, speechRate, 0, speechRate); err != nil {
		t.Fatal(err)
	}
	for _, sample := range [][]byte{{9, 0}, {0xf7, 0xff}, {0, 0x80}, {0xff, 0x7f}} {
		for _, at := range []int{0, len(pcm) / 2, len(pcm) - 2} {
			window := bytes.Clone(pcm)
			copy(window[at:], sample)
			if silentSpeechWindow(window) {
				t.Fatalf("discarded sample %x at %d", sample, at)
			}
		}
	}
}
