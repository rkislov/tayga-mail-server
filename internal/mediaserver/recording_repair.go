// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/tayga/tms/internal/meetingmedia"
)

const checkpointName = ".tayga-capture.json"

type savedVideo struct {
	First  time.Duration
	Frames uint32
	Bytes  int64
}
type savedCapture struct {
	ID, Room string
	Command  meetingmedia.RecordingCommand
	Started  time.Time
	Duration time.Duration
	Audio    map[string]int64
	Video    map[string]savedVideo
}

// Both the original writer and any repair worker take the same non-blocking
// lock. On shared storage a second node must never truncate a live recording.
func acquireArchive(dir string) (*flock.Flock, error) {
	l := flock.New(filepath.Join(dir, ".tayga-writer.lock"), flock.SetPermissions(0600))
	ok, err := l.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, os.ErrExist
	}
	return l, nil
}

func storeMetadata(dir, name string, data []byte) error {
	return commitMetadata(dir, name, data, os.Rename)
}

// The optional fencing check and rename run after the slow file sync.
func commitMetadata(dir, name string, data []byte, commit func(string, string) error) error {
	f, err := os.CreateTemp(dir, ".writing-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return commit(f.Name(), filepath.Join(dir, name))
}

func (w *archiveWriter) checkpoint() error {
	w.checkpointSpeech()
	j := w.job
	if j.command.GroupID == "" {
		return nil
	}
	save := savedCapture{ID: j.id, Room: j.room, Command: j.command, Started: j.mediaStart().UTC(), Duration: w.duration, Audio: map[string]int64{}, Video: map[string]savedVideo{}}
	for id, a := range w.microphones {
		if a.samples > 0 {
			save.Audio[id] = a.samples
		}
	}
	for key, v := range w.video {
		if v.frames > 0 {
			save.Video[key] = savedVideo{First: v.first, Frames: v.frames, Bytes: v.bytesWritten}
		}
	}
	data, err := json.Marshal(save)
	if err != nil {
		return err
	}
	if err := storeMetadata(j.path, checkpointName, data); err != nil {
		return err
	}
	j.live.offer(save)
	return nil
}

func (w *archiveWriter) closeStreams() {
	w.stopSpeech()
	for _, a := range w.microphones {
		if a.file != nil {
			_ = a.file.Close()
			a.file = nil
		}
	}
	for _, v := range w.video {
		if v.file != nil {
			_ = v.file.Close()
			v.file = nil
		}
	}
}

func (w *archiveWriter) publish(failure error) error {
	state := "ready"
	if failure != nil {
		state = "error"
	}
	data, err := json.Marshal(w.manifest(state))
	if err != nil {
		return err
	}
	j := w.job
	if err = storeMetadata(j.path, "manifest.json", data); err != nil {
		return err
	}
	if err = storeMetadata(j.path, ".tayga-recording-complete", []byte(j.id)); err != nil {
		return err
	}
	if failure == nil {
		if w.compressed {
			if dir, openErr := os.OpenRoot(j.path); openErr == nil {
				cleanupAudio(dir, w.audioTracks())
				dir.Close()
			}
		}
		j.store.wakeReplication()
	}
	_ = os.Remove(filepath.Join(j.path, checkpointName))
	for _, v := range w.rendered {
		_ = os.Remove(filepath.Join(j.path, v.name))
	}
	return nil
}

// Only recover private, incomplete directories carrying a coordinator-created
// checkpoint. No filename or FFmpeg argument can be supplied by a manifest.
func (s *recordStore) recoverArchives() {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return
	}
	defer root.Close()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if s.ctx.Err() != nil {
			return
		}
		if !e.IsDir() || !validID(e.Name()) {
			continue
		}
		d := archiveFolder(root, e.Name())
		if d == nil {
			continue
		}
		_, err = d.Lstat(checkpointName)
		if err == nil {
			err = s.repair(d, e.Name())
			if err != nil && !errors.Is(err, os.ErrExist) {
				log.Printf("cannot recover recording %s: %v", e.Name(), err)
			}
		}
		d.Close()
	}
}

func resumeTrack(d *os.Root, name string, size int64) (*os.File, error) {
	info, err := d.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() < size || size < 1 {
		return nil, os.ErrInvalid
	}
	f, err := d.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	check, err := f.Stat()
	if err != nil || !os.SameFile(info, check) {
		f.Close()
		return nil, os.ErrInvalid
	}
	if err = f.Truncate(size); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// A failed transfer or a crash can leave a newly joined microphone on disk
// without its first checkpoint. Keep it private even if AAC falls back to WAV.
func quarantineUnconfirmed(d *os.Root, snap savedCapture) error {
	entries, err := os.ReadDir(d.Name())
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "mic-") || !meetingmedia.ArchiveFileName(name) {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, "mic-"), filepath.Ext(name))
		if _, ok := snap.Audio[id]; ok {
			continue
		}
		if err := d.Rename(name, ".unconfirmed-"+name); err != nil {
			return err
		}
	}
	return nil
}

func (s *recordStore) repair(d *os.Root, id string) error {
	return s.repairAt(d, id, filepath.Join(s.dir, id))
}

func (s *recordStore) repairAt(d *os.Root, id, path string) error {
	lock, err := acquireArchive(path)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	var snap savedCapture
	data := readMetadata(d, checkpointName, 512<<10)
	if len(data) == 0 {
		return nil
	}
	if json.Unmarshal(data, &snap) != nil || snap.ID != id || !validID(snap.Room) || snap.Started.IsZero() || snap.Duration <= 0 || snap.Duration > 2*time.Hour || !snap.Command.Valid() || snap.Command.Action != "start" || !validID(snap.Command.Owner) || !validID(snap.Command.GroupID) || (snap.Command.Part == 1) != (snap.Command.GroupID == id) || len(snap.Audio) > maxRecordSources || len(snap.Video) > maxRecordSources*2 {
		return os.ErrInvalid
	}
	tracks := []string{"mix"}
	for sid := range snap.Audio {
		if !validID(sid) {
			return os.ErrInvalid
		}
		tracks = append(tracks, "mic-"+sid)
	}
	if _, err = d.Lstat(".tayga-recording-complete"); !os.IsNotExist(err) {
		var m archiveManifest
		if string(readMetadata(d, ".tayga-recording-complete", 36)) == id &&
			json.Unmarshal(readMetadata(d, "manifest.json", 4096), &m) == nil &&
			m.ID == id && m.Room == snap.Room && m.Scope == snap.Command.Scope && m.State == "ready" && m.AudioFormat == "aac" {
			cleanupAudio(d, tracks)
			_ = d.Remove(checkpointName)
		}
		return nil
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
	if err := quarantineUnconfirmed(d, snap); err != nil {
		return err
	}
	job := &recordJob{store: s, id: id, room: snap.Room, command: snap.Command, path: path, started: snap.Started}
	w := &archiveWriter{job: job, recovered: true, duration: snap.Duration, microphones: map[string]*recordAudio{}, video: map[string]*recordVideo{}}
	defer w.closeStreams()
	for sid, n := range snap.Audio {
		if !validID(sid) || n <= 0 || n > (int64(snap.Duration/time.Millisecond)+2000)*48 {
			return os.ErrInvalid
		}
		f, e := resumeTrack(d, "mic-"+sid+".wav", 44+n*2)
		if e != nil {
			return e
		}
		w.microphones[sid] = &recordAudio{file: f, samples: n}
	}
	for key, v := range snap.Video {
		camera := strings.HasPrefix(key, "camera-") && validID(strings.TrimPrefix(key, "camera-"))
		screen := strings.HasPrefix(key, "screen-") && validID(strings.TrimPrefix(key, "screen-"))
		if (!camera && !screen && key != "speaker") || v.First < 0 || v.First > snap.Duration || v.Frames == 0 || v.Bytes < 32+int64(v.Frames)*13 {
			return os.ErrInvalid
		}
		name := key + ".ivf"
		f, e := resumeTrack(d, name, v.Bytes)
		if e != nil {
			return e
		}
		w.video[key] = &recordVideo{file: f, name: name, first: v.First, frames: v.Frames, bytesWritten: v.Bytes}
	}
	// Previous outputs without a completion marker are uncommitted. Only
	// replace derived files. All original microphone and video tracks remain
	// until the new archive has been published successfully.
	derived := []string{"transcript.txt", "minutes.txt", "mix.wav", "conference.partial.mp4", "screen.partial.mp4", "conference.mp4", "screen.mp4"}
	for _, name := range tracks {
		derived = append(derived, name+".m4a", name+".partial.m4a")
	}
	for _, name := range derived {
		if info, e := d.Lstat(name); e == nil {
			if !info.Mode().IsRegular() {
				return os.ErrInvalid
			}
			if err = d.Remove(name); err != nil {
				return err
			}
		} else if !os.IsNotExist(e) {
			return e
		}
	}
	if err = w.finalize(); err != nil {
		return fmt.Errorf("repair capture: %w", err)
	}
	w.closeStreams()
	return w.publish(nil)
}
