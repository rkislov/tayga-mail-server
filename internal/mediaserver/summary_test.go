// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSpeakerIsolation(t *testing.T) {
	bank := microphoneVoices{}
	vec := func(i int) []float32 { v := make([]float32, 192); v[i] = 2; return v }
	if bank.assign("one", vec(1)) != 1 || bank.assign("one", vec(2)) != 2 ||
		bank.assign("one", vec(1)) != 1 || bank.assign("two", vec(2)) != 1 || bank.assign("two", nil) != 0 {
		t.Fatal("bad voice assignment")
	}
	text, minutes := namedDocuments(context.Background(), &recordJob{}, []speechLine{{0, 1500, "p#1", "наша цель проверить связь"}, {2000, 3100, "p#2", "решили провести тест"}}, map[string]string{"p": "Зал\nА"}, "")
	if !strings.Contains(text, "Зал А · Голос 2 · Микрофон 1") || strings.Contains(text, "Микрофон 2") || !strings.Contains(minutes, "Голос 1") {
		t.Fatal(text, minutes)
	}
	if languageSummary(context.Background(), "", []speechLine{{0, 0, "", "речь"}}, nil) != "" {
		t.Fatal("LLM must be opt-in")
	}
}

func TestCaptionAudioSeparation(t *testing.T) {
	var b captionBatch
	at := time.Now()
	id1, id2 := uuid.NewString(), uuid.NewString()
	var packet []byte
	for i := range 5 {
		f := captionFrame{at: at, tracks: []captionTrack{{id: id1, pcm: voiceFrame{123}}}}
		if i == 3 {
			f.tracks = append(f.tracks, captionTrack{id: id2, pcm: voiceFrame{456}})
		}
		packet = b.push(f, at, 15)
	}
	const stride = 36 + 9600
	if len(packet) != 6+stride*2 || string(packet[6:42]) != id1 || string(packet[6+stride:42+stride]) != id2 || packet[0] != 15 || packet[1] != 2 {
		t.Fatal("track framing")
	}
	for i := range 5 {
		if binary.LittleEndian.Uint16(packet[42+1920*i:]) != 123 {
			t.Fatal("first microphone")
		}
		expected := uint16(0)
		if i == 3 {
			expected = 456
		}
		if binary.LittleEndian.Uint16(packet[42+stride+1920*i:]) != expected {
			t.Fatal("speech leaked across tracks")
		}
	}
}

// Golden synthetic Gomon dialogue. The two original tracks are mixed before
// recognition, so speaker labels cannot be inferred from the session IDs.
func TestGomonSharedMicrophone(t *testing.T) {
	file, engine, model := os.Getenv("TAYGA_TEST_DIALOG"), os.Getenv("TAYGA_TEST_SPEECH"), os.Getenv("TAYGA_TEST_SPEECH_MODEL")
	if file == "" || engine == "" || model == "" {
		t.Skip("requires Gomon synthetic dialogue and shared-mic profile")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	id := uuid.NewString()
	if err = os.WriteFile(filepath.Join(dir, "mic-"+id+".wav"), append(make([]byte, 44), data...), 0600); err != nil {
		t.Fatal(err)
	}
	job := &recordJob{path: dir, room: "Тестовая встреча", started: time.Now(), store: &recordStore{speech: engine, speechModel: model, summaryModel: os.Getenv("TAYGA_TEST_SUMMARY_MODEL")}}
	w := archiveWriter{job: job, microphones: map[string]*recordAudio{id: {name: "Переговорная", samples: int64(len(data) / 2)}}}
	if err = w.transcribe(); err != nil {
		t.Fatal(err)
	}
	lines := w.speechProgress.lines
	if len(lines) != 5 {
		t.Fatalf("expected five turns, got %d", len(lines))
	}
	for i, l := range lines {
		if l.speaker != voiceID(id, 1+i%2) {
			t.Fatalf("turn %d, wrong speaker", i+1)
		}
	}
	for _, name := range []string{"transcript.txt", "minutes.txt"} {
		doc, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "minutes.txt" && job.store.summaryModel != "" && !strings.Contains(string(doc), "сводка ИИ") {
			t.Fatal("local LLM unavailable")
		}
		if out := os.Getenv("TAYGA_TEST_SPEECH_OUTPUT"); out != "" {
			if err = os.WriteFile(filepath.Join(out, name), doc, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// No real users or network services required.
func TestAnonymousEvent(t *testing.T) {
	b, err := json.Marshal(captionEvent{Voice: 1, Speaker: "p", Name: "Анна", Millis: 100, Text: "здравствуйте"})
	if err != nil || strings.Contains(string(b), "vector") || !strings.Contains(string(b), `"voice":1`) {
		t.Fatal(string(b), err)
	}
}

func TestSummaryUsesOnlyExistingQuotes(t *testing.T) {
	rows := []transcriptRow{{1, "00:01", "Анна", "когда будет готов отчёт"}, {2, "00:03", "Борис", "если пройдут тесты"}}
	got := renderSummary(`{"topic":"Сроки","ids":[2,1,1,8],"decision":"завтра"}`, rows)
	if strings.Contains(got, "завтра") || strings.Count(got, "отчёт") != 1 || strings.Index(got, "Анна") >= strings.Index(got, "Борис") {
		t.Fatal(got)
	}
	if renderSummary(`{"topic":"Сроки","ids":[77]}`, rows) != "" {
		t.Fatal("invented reference accepted")
	}
	if validateGigaAM(os.Args[0], t.TempDir()) == nil {
		t.Fatal("empty model accepted")
	}
}
