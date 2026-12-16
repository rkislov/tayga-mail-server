package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const archiveRoom = "tms-0123456789abcdef0123456789abcdef"
const archiveID = "12345678-0077-4000-8000-012345678901"
const archiveFileURL = archiveAPI + archiveRoom + "/" + archiveID + "/conference.mp4"

func archiveFixture(n int64) recordingEntry {
	return recordingEntry{ID: archiveID, GroupID: archiveID, Part: 1, Automatic: true, Started: time.Date(2026, 12, 16, 10, 0, 0, 0, time.Local), DurationMS: 3600000, Files: []recordingFile{{"conference.mp4", n}}}
}
func TestMeetingArchiveList(t *testing.T) {
	entry := archiveFixture(1 << 32)
	entry.Files = append(entry.Files, recordingFile{"mic-" + archiveID + ".wav", 12}, recordingFile{"../escape.wav", 33})
	next := archiveFixture(800)
	next.ID = "99887766" + next.ID[8:]
	next.Part = 2
	next.Started = entry.Started.Add(time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != archiveAPI+archiveRoom || r.Header.Get("Authorization") != "Bearer owner" || r.Method != "GET" {
			t.Errorf("unexpected list request")
		}
		_ = json.NewEncoder(w).Encode(recordingIndex{Recordings: []recordingEntry{next, entry, {ID: "bad"}}})
	}))
	defer srv.Close()
	c := newClient(t.Context(), nil, account{Origin: srv.URL, Tokens: tokens{Access: "owner"}})
	list, err := c.recordingList(t.Context(), archiveRoom)
	if err != nil || !list.Partial || len(list.Recordings) != 2 || list.Recordings[0].ID != archiveID || len(list.Recordings[0].Files) != 2 || list.Recordings[0].Files[0].Size != 1<<32 {
		t.Fatal(list, err)
	}
	if _, err = c.recordingList(t.Context(), archiveRoom+"/../admin"); err != badArchive {
		t.Fatal("invalid room accepted")
	}
	for _, file := range []string{"mic-" + archiveID + ".wav/../index", "../screen.mp4", "mix.wav?key=1", "conference.mp4.exe", "mic-..\\file.wav", "other.mp4", "mic-00000000-0000-0000-0000-000000000000.wav", "mix.m4a?token=0", "mic-" + archiveID + ".wav.m4a", "mic-../sound.m4a", "../minutes.txt", "transcript.txt.exe"} {
		if (recordingFile{file, 20}).valid() {
			t.Fatal(file)
		}
	}
}
func TestMeetingArchiveWebinar(t *testing.T) {
	t.Setenv("TAYGA_KES_ADAPTER", "")
	clip := archiveFixture(14)
	clip.Replica = "verified"
	clip.Files = append(clip.Files, recordingFile{"mix.m4a", 9}, recordingFile{"mic-" + archiveID + ".m4a", 9}, recordingFile{"minutes.txt", 9}, recordingFile{"transcript.txt", 9})
	var creates atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer owner" {
			t.Error("missing owner token")
		}
		switch r.URL.Path {
		case vks + "meetings":
			creates.Add(1)
			var body struct {
				Webinar      bool
				Participants []string
			}
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || !body.Webinar || len(body.Participants) != 5 {
				t.Error("incorrect webinar request")
			}
			_ = json.NewEncoder(w).Encode(meeting{Room: archiveRoom, OwnerID: "owner", Webinar: true, Provider: nativeSFU})
		case archiveAPI + archiveRoom:
			_ = json.NewEncoder(w).Encode(recordingIndex{Recordings: []recordingEntry{clip}})
		case archiveAPI + archiveRoom + "/" + archiveID + "/transcript.txt", archiveAPI + archiveRoom + "/" + archiveID + "/minutes.txt":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprint(w, "synthetic")
		case archiveAPI + archiveRoom + "/" + archiveID + "/mix.m4a", archiveAPI + archiveRoom + "/" + archiveID + "/mic-" + archiveID + ".m4a":
			w.Header().Set("Content-Type", "audio/mp4")
			fmt.Fprint(w, "synthetic")
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := newClient(t.Context(), nil, account{ID: "owner", Origin: srv.URL, Tokens: tokens{Access: "owner"}})
	guests := []string{"one@example.test", "two@example.test", "three@example.test", "four@example.test", "five@example.test"}
	if _, err := c.createMeetingWithWebinar("Test", append(guests, "six@example.test"), true); err == nil || creates.Load() != 0 {
		t.Fatal("sent oversized webinar request")
	}
	item, err := c.createMeetingWithWebinar("Test", guests, true)
	if err != nil || !item.Webinar || !item.recordingOwner(c) || creates.Load() != 1 {
		t.Fatal(item, err)
	}
	list, err := c.recordingList(t.Context(), item.Room)
	if err != nil || list.Partial || len(list.Recordings) != 1 || len(list.Recordings[0].Files) != 5 {
		t.Fatal(list, err)
	}
	entry := list.Recordings[0]
	if entry.replicaLabel() != "Резервная копия проверена" || (recordingEntry{Replica: "pending"}).replicaLabel() != "Ожидается резервная копия" || (recordingEntry{Replica: "unknown"}).replicaLabel() != "" || (recordingEntry{}).replicaLabel() != "" {
		t.Fatal("unexpected replica label")
	}
	dir := t.TempDir()
	for _, file := range entry.Files[1:] {
		saved, err := c.saveRecording(t.Context(), item.Room, entry, file, dir, nil)
		if err != nil || !strings.HasSuffix(saved, file.Name) {
			t.Fatal(saved, err)
		}
		if data, err := os.ReadFile(filepath.Join(dir, saved)); err != nil || string(data) != "synthetic" {
			t.Fatal("incorrect archive payload", err)
		}
	}
}
func TestMeetingArchiveResume(t *testing.T) {
	t.Setenv("TAYGA_KES_ADAPTER", "")
	const n = int64(archiveRange + 3)
	entry := archiveFixture(n)
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != archiveFileURL || r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("wrong request")
		}
		var start, end int64
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil || end >= n {
			w.WriteHeader(400)
			return
		}
		attempt := attempts.Add(1)
		if attempt == 2 && (start != 2 || r.Header.Get("If-Range") != "\"v1\"") {
			t.Error("incorrect resume offset or entity tag", start)
		}
		w.Header().Set("Content-Length", fmt.Sprint(end-start+1))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, n))
		w.Header().Set("ETag", "\"v1\"")
		w.WriteHeader(206)
		if attempt == 1 {
			_, _ = w.Write([]byte{0, 1})
			return
		}
		time.Sleep(3 * time.Millisecond)
		buf := make([]byte, 16<<10)
		for start <= end {
			b := buf[:min(int64(len(buf)), end-start+1)]
			for i := range b {
				b[i] = byte(start + int64(i))
			}
			if _, err := w.Write(b); err != nil {
				return
			}
			start += int64(len(b))
		}
	}))
	defer srv.Close()
	c := newClient(t.Context(), nil, account{Origin: srv.URL, Tokens: tokens{Access: "secret"}})
	c.http.Timeout = time.Nanosecond
	dir := t.TempDir()
	var last int64
	saved, err := c.saveRecording(t.Context(), archiveRoom, entry, entry.Files[0], dir, func(done int64) {
		if done <= last || done-last > 128<<10 {
			t.Fatal(done, last)
		}
		last = done
	})
	if err != nil || last != n || attempts.Load() != 3 {
		t.Fatal(saved, last, err, attempts.Load())
	}
	in, err := os.Open(filepath.Join(dir, saved))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	pos := int64(0)
	buf := make([]byte, 32<<10)
	for {
		count, e := in.Read(buf)
		for _, v := range buf[:count] {
			if v != byte(pos) {
				t.Fatal("corrupt resumed file at", pos)
			}
			pos++
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
	}
	if pos != n {
		t.Fatal("wrong size", pos)
	}
}

type archiveTransport func(*http.Request) (*http.Response, error)

func (f archiveTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type archiveZeros struct{}

func (archiveZeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }
func TestMeetingArchiveLargeStream(t *testing.T) {
	// Exercise int64 accounting without writing a multi-gigabyte file to disk.
	const size = int64(1<<31) + 17
	c := newClient(t.Context(), nil, account{Origin: "http://127.0.0.1", Tokens: tokens{Access: "secret"}})
	var last int64
	c.http.Transport = archiveTransport(func(r *http.Request) (*http.Response, error) {
		var first, end int64
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &first, &end); err != nil || first != last || end >= size || end-first >= archiveRange {
			t.Fatal(first, end, err)
		}
		n := end - first + 1
		headers := make(http.Header)
		headers.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, end, size))
		return &http.Response{StatusCode: 206, ContentLength: n, Header: headers, Body: io.NopCloser(io.LimitReader(archiveZeros{}, n))}, nil
	})
	err := c.transferRecording(t.Context(), archiveFileURL, size, io.Discard, func(n int64) {
		if n-last > 128<<10 {
			t.Fatal("unbounded buffer")
		}
		last = n
	})
	if err != nil || last != size {
		t.Fatal(err, last)
	}
	t.Logf("synthetic transport %d bytes, writes <=128 KiB", last)
}
func TestMeetingArchiveNoOverwrite(t *testing.T) {
	t.Setenv("TAYGA_KES_ADAPTER", "")
	dir := t.TempDir()
	entry := archiveFixture(4)
	var rotated atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == api+"auth/token" {
			rotated.Add(1)
			fmt.Fprint(w, `{"access_token":"new"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer new" {
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, "data")
	}))
	defer srv.Close()
	c := newClient(t.Context(), nil, account{Origin: srv.URL, Tokens: tokens{Access: "old", Refresh: "refresh"}})
	save := func() (string, error) {
		return c.saveRecording(t.Context(), archiveRoom, entry, entry.Files[0], dir, nil)
	}
	name, err := save()
	if err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(dir, name)
	if err = os.WriteFile(first, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := save()
	if err != nil || second == name || rotated.Load() != 1 {
		t.Fatal("duplicate name or token refresh", second, err)
	}
	if data, err := os.ReadFile(first); err != nil || string(data) != "existing" {
		t.Fatal("overwritten", err)
	}
	t.Setenv("TAYGA_KES_ADAPTER", filepath.Join(dir, "missing-adapter"))
	if _, err = save(); err == nil || !strings.Contains(err.Error(), "KES") {
		t.Fatal("unverified file published", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
		t.Fatal("leaked temp", files, err)
	}
}
func TestMeetingArchiveFailure(t *testing.T) {
	t.Setenv("TAYGA_KES_ADAPTER", "")
	for _, scenario := range []string{"redirect", "range", "short", "oversize", "cancel", "forbidden"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			entry := archiveFixture(4)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != archiveFileURL {
					t.Error("redirect followed")
				}
				switch scenario {
				case "redirect":
					http.Redirect(w, r, "/other", 302)
				case "range":
					w.Header().Set("Content-Range", "bytes 1-4/5")
					w.WriteHeader(206)
					fmt.Fprint(w, "data")
				case "short":
					fmt.Fprint(w, "123")
				case "oversize":
					fmt.Fprint(w, "12345")
				case "cancel":
					fmt.Fprint(w, "123")
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				case "forbidden":
					w.WriteHeader(403)
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			c := newClient(t.Context(), nil, account{Origin: srv.URL, Tokens: tokens{Access: "secret"}})
			_, err := c.saveRecording(ctx, archiveRoom, entry, entry.Files[0], dir, func(n int64) {
				if scenario == "cancel" {
					cancel()
				}
			})
			if err == nil || scenario == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(scenario, err)
			}
			if files, e := os.ReadDir(dir); e != nil || len(files) != 0 {
				t.Fatal("leaked file", files, e)
			}
		})
	}
}

func TestMeetingArchiveView(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	a.Settings().SetTheme(desktopTheme{theme.DefaultTheme()})
	w := a.NewWindow("Тайга")
	defer w.Close()
	w.SetPadded(false)
	w.Resize(fyne.NewSize(1100, 736))
	c := newClient(t.Context(), nil, account{ID: "owner"})
	d := &desk{w: w, c: c, pane: container.NewStack()}
	w.SetContent(d.pane)
	capture := func(name string) {
		t.Helper()
		if dir := os.Getenv("TAYGA_ARCHIVE_SCREENSHOTS"); dir != "" {
			f, err := os.Create(filepath.Join(dir, "archive-"+name+"-c11.png"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err = png.Encode(f, w.Canvas().Capture()); err != nil {
				t.Fatal(err)
			}
		}
	}
	clip := archiveFixture(795 << 20)
	clip.Replica = "verified"
	clip.Files = append(clip.Files, recordingFile{"minutes.txt", 7 << 10}, recordingFile{"transcript.txt", 58 << 10}, recordingFile{"screen.mp4", 172 << 20}, recordingFile{"mix.m4a", 21 << 20}, recordingFile{"mic-" + archiveID + ".m4a", 19 << 20})
	part2 := archiveFixture(276 << 20)
	part2.Replica = "pending"
	part2.ID = "baf11180" + clip.ID[8:]
	part2.Part = 2
	part2.Started = part2.Started.Add(time.Hour)
	part2.DurationMS = 900000
	index := recordingIndex{Recordings: []recordingEntry{clip, part2}}
	item := meeting{Room: archiveRoom, OwnerID: "owner", Title: "Обучение сотрудников", Webinar: true, Created: clip.Started, Provider: nativeSFU}
	other := item
	other.OwnerID, other.Title, other.Webinar = "guest", "Обсуждение проекта", false
	if !item.recordingOwner(c) || other.recordingOwner(c) {
		t.Fatal("recording owner")
	}
	d.meetingList(d.pane, []meeting{item, other})
	capture("history")
	panel := d.recordingDialog(t.Context(), item, func(ctx context.Context, apply func(recordingIndex, error)) { apply(index, nil) })
	if s := panel.MinSize(); s.Width > 880 || s.Height > 650 {
		t.Fatal("oversized dialog", s)
	}
	capture("files")
	panel.Hide()
	var got string
	browser := recordingBrowser(index, func(entry recordingEntry, file recordingFile) { got = entry.ID + "/" + file.Name })
	set(d.pane, browser)
	var lists []*widget.List
	var visitBrowser func(obj)
	visitBrowser = func(o obj) {
		switch v := o.(type) {
		case *fyne.Container:
			for _, child := range v.Objects {
				visitBrowser(child)
			}
		case *widget.List:
			lists = append(lists, v)
		case *widget.Button:
			test.Tap(v)
		}
	}
	visitBrowser(browser)
	if len(lists) != 2 {
		t.Fatal("missing lists", len(lists))
	}
	if lists[0].Length() == 6 {
		lists[0], lists[1] = lists[1], lists[0]
	}
	if lists[1].Length() != 6 {
		t.Fatal("missing files")
	}
	micRow := lists[1].CreateItem()
	lists[1].UpdateItem(5, micRow)
	visitBrowser(micRow)
	if got != clip.ID+"/mic-"+archiveID+".m4a" {
		t.Fatal("incorrect microphone download", got)
	}
	lists[1].UpdateItem(1, micRow)
	visitBrowser(micRow)
	if got != clip.ID+"/minutes.txt" {
		t.Fatal("incorrect minutes download", got)
	}
	lists[1].Select(5)
	lists[0].Select(1)
	if lists[1].Length() != 1 {
		t.Fatal("files from previous part")
	}
	row := lists[1].CreateItem()
	lists[1].UpdateItem(0, row)
	visitBrowser(row)
	if got != part2.ID+"/conference.mp4" {
		t.Fatal("wrong download target", got)
	}
	m, state := gridFixture(6)
	m.c = c
	m.slot, m.admitted.Room.Stage, m.admitted.Room.Webinar = 0, 6, true
	state.layout, state.pages, state.ActiveSpeaker = 0, 1, "1"
	state.Participants, state.Room.Participants = state.Participants[1:], 41
	state.CanRecord, state.Recording, state.RecordingAutomatic, state.RecordingPart = true, true, true, 2
	state.RecordingSpeech = true
	refresh, update := d.liveView(t.Context(), m, item)
	refresh(state)
	update()
	capture("live")
	if s := d.pane.MinSize(); s.Width > 1100 {
		t.Fatal("oversized header", s)
	}
	var archive, toggle *widget.Button
	var visit func(obj)
	visit = func(o obj) {
		switch v := o.(type) {
		case *fyne.Container:
			for _, child := range v.Objects {
				visit(child)
			}
		case *widget.Button:
			if v.Text == "Записи" {
				archive = v
			} else if v.Text == "Стоп" {
				toggle = v
			}
		}
	}
	visit(d.pane)
	if archive == nil || !archive.Visible() {
		t.Fatal("no archive in live meeting")
	}
	if toggle == nil || !toggle.Visible() || toggle.Disabled() {
		t.Fatal("no stop action for organizer")
	}
	test.Tap(toggle)
	if cmd := m.recordCommand.Swap(nil); cmd == nil || cmd.action != "stop" {
		t.Fatal("no stop command for automatic webinar recording")
	}
	state.Recording, state.RecordingAutomatic, state.RecordingPart = false, false, 0
	refresh(state)
	if toggle.Text != "Записать" || toggle.Disabled() {
		t.Fatal("cannot start webinar recording")
	}
	state.Recording = true
	state.CanRecord = false
	c.ID = "other"
	refresh(state)
	update()
	if archive.Visible() || toggle.Visible() {
		t.Fatal("recording controls shown to presenter")
	}
	m.slot = -1
	refresh(state)
	if archive.Visible() || toggle.Visible() {
		t.Fatal("recording controls shown to viewer")
	}
}
