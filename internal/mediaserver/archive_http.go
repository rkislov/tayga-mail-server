// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

type archiveManifest struct {
	Transcribed                                           bool `json:",omitempty"`
	replicaFiles                                          map[string]int64
	digest                                                string
	AudioFormat                                           string
	AudioFallback                                         bool `json:",omitempty"`
	Recovered                                             bool
	ID, Room, State, Layout, Screen, Scope, GroupID       string
	Part                                                  int
	Automatic                                             bool
	Started                                               time.Time
	DurationMS                                            int64
	Microphones, VideoTracks, Width, Height, MaxVideoKbps int
}

// Choose a single committed set for download and replication. WAV sources
// may still be on disk following a crash after the completion marker.
func (m archiveManifest) allowsFile(name string) bool {
	if !meetingmedia.ArchiveFileName(name) || m.replicaFiles != nil && m.replicaFiles[name] == 0 {
		return false
	}
	switch {
	case name == "transcript.txt" || name == "minutes.txt":
		return m.Transcribed
	case strings.HasSuffix(name, ".wav"):
		return m.AudioFormat == "" || m.AudioFormat == "wav"
	case strings.HasSuffix(name, ".m4a"):
		return m.AudioFormat == "aac"
	default:
		return true
	}
}

func (a *archiveWriter) manifest(state string) archiveManifest {
	j := a.job
	format := "wav"
	if a.compressed {
		format = "aac"
	}
	return archiveManifest{
		ID: j.id, Room: j.room, State: state, Layout: j.command.Layout, Screen: j.command.Screen,
		Scope: j.command.Scope, GroupID: j.command.GroupID, Part: j.command.Part, Recovered: a.recovered,
		Automatic: j.command.Automatic, Started: j.mediaStart().UTC(), DurationMS: a.duration.Milliseconds(),
		Microphones: len(a.microphones), VideoTracks: len(a.video), Width: j.store.width, Height: j.store.height, MaxVideoKbps: j.store.kbps,
		Transcribed: a.transcribed,
		AudioFormat: format, AudioFallback: state == "ready" && j.store.compressAudio && !a.compressed,
	}
}

func archiveFolder(store *os.Root, id string) *os.Root {
	if !validID(id) {
		return nil
	}
	info, err := store.Lstat(id)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil
	}
	folder, err := store.OpenRoot(id)
	if err != nil {
		return nil
	}
	return folder
}

func regularFile(d *os.Root, name string) (*os.File, os.FileInfo) {
	return openRegularFile(d, name, os.O_RDONLY)
}

func openRegularFile(d *os.Root, name string, mode int) (*os.File, os.FileInfo) {
	info, err := d.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return nil, nil
	}
	f, err := d.OpenFile(name, mode, 0)
	if err != nil {
		return nil, nil
	}
	now, err := f.Stat()
	if err != nil || !os.SameFile(info, now) {
		f.Close()
		return nil, nil
	}
	return f, now
}

func readMetadata(d *os.Root, name string, limit int64) []byte {
	f, info := regularFile(d, name)
	if f == nil {
		return nil
	}
	defer f.Close()
	if info.Size() > limit {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil
	}
	return data
}

// Only a completed part carrying the authenticated owner's scope may leave
// the recorder. Older manifests lacking ownership metadata remain private.
func openPart(store *os.Root, room, scope, id string) (*os.Root, meetingmedia.ArchivePart, archiveManifest) {
	var p meetingmedia.ArchivePart
	var m archiveManifest
	d := archiveFolder(store, id)
	if d == nil {
		return nil, p, m
	}
	if string(readMetadata(d, ".tayga-recording-complete", 36)) != id || json.Unmarshal(readMetadata(d, "manifest.json", 4096), &m) != nil || m.Room != room || m.ID != id || m.Scope != scope || m.State != "ready" {
		d.Close()
		return nil, p, m
	}
	_, markerErr := d.Lstat(replicaMarker)
	_, indexErr := d.Lstat(".tayga-index.json")
	if !os.IsNotExist(markerErr) || !os.IsNotExist(indexErr) {
		receipt, ok := readReceipt(d, replicaMarker, "")
		if ok {
			m.replicaFiles = checkedReplica(d, id, receipt, 0)
		}
		if m.replicaFiles == nil {
			d.Close()
			return nil, p, m
		}
		m.digest = receipt.Digest
	} else if receipt, ok := readReceipt(d, replicaAck, ""); ok {
		m.digest = receipt.Digest
	}
	p = meetingmedia.ArchivePart{ID: id, GroupID: m.GroupID, Part: m.Part, Started: m.Started, DurationMS: m.DurationMS, Recovered: m.Recovered, Automatic: m.Automatic}
	return d, p, m
}

func listArchivePart(store *os.Root, room, scope, id string) (meetingmedia.ArchivePart, bool) {
	d, p, m := openPart(store, room, scope, id)
	if d == nil {
		return p, false
	}
	defer d.Close()
	contents, err := d.Open(".")
	if err != nil {
		return p, false
	}
	defer contents.Close()
	entries, err := contents.ReadDir(-1)
	if err != nil {
		return p, false
	}
	for _, e := range entries {
		if !m.allowsFile(e.Name()) {
			continue
		}
		info, err := d.Lstat(e.Name())
		if err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			p.Files = append(p.Files, meetingmedia.ArchiveFile{Name: e.Name(), Size: info.Size()})
		}
	}
	slices.SortFunc(p.Files, func(a, b meetingmedia.ArchiveFile) int { return strings.Compare(a.Name, b.Name) })
	return p, p.Valid()
}

func (n *Node) serveArchive(w http.ResponseWriter, r *http.Request, room string, parts []string) {
	scope := r.Header.Get(meetingmedia.ArchiveScopeHeader)
	if !meetingmedia.ValidArchiveScope(scope) {
		http.NotFound(w, r)
		return
	}
	if n.recorder == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	store, err := os.OpenRoot(n.recorder.dir)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer store.Close()
	var standby *os.Root
	if n.live != nil {
		standby, _ = os.OpenRoot(n.live.dir)
		if standby != nil {
			defer standby.Close()
		}
	}
	if len(parts) == 2 {
		id, name := parts[0], parts[1]
		if !meetingmedia.ArchiveFileName(name) || strings.Contains(r.Header.Get("Range"), ",") {
			http.NotFound(w, r)
			return
		}
		d, _, m := openPart(store, room, scope, id)
		if d == nil && standby != nil {
			d, _, m = openPart(standby, room, scope, id)
			if d != nil {
				w.Header().Set(meetingmedia.ArchiveRecoveryHeader, "1")
			}
		}
		if d == nil {
			http.NotFound(w, r)
			return
		}
		defer d.Close()
		if !m.allowsFile(name) {
			http.NotFound(w, r)
			return
		}
		f, info := regularFile(d, name)
		if f == nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		if m.replicaFiles != nil && info.Size() != m.replicaFiles[name] {
			http.NotFound(w, r)
			return
		}
		if m.digest != "" {
			w.Header().Set(digestHeader, m.digest)
		}
		w.Header().Set("Content-Type", meetingmedia.ArchiveContentType(name))
		w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
		http.ServeContent(w, r, name, info.ModTime(), f)
		return
	}
	list := meetingmedia.ArchiveList{Recordings: []meetingmedia.ArchivePart{}}
	seen := make(map[string]bool)
	for _, src := range []*os.Root{store, standby} {
		if src == nil {
			continue
		}
		file, err := src.Open(".")
		if err != nil {
			list.Partial = true
			continue
		}
		for {
			entries, readErr := file.ReadDir(128)
			for _, e := range entries {
				if r.Context().Err() != nil {
					file.Close()
					return
				}
				if !e.IsDir() || seen[e.Name()] {
					continue
				}
				if p, ok := listArchivePart(src, room, scope, e.Name()); ok {
					if len(list.Recordings) >= meetingmedia.MaxArchiveParts {
						list.Partial = true
						break
					}
					seen[p.ID] = true
					if src == standby {
						p.Salvaged = true
					} else {
						p.Replica = n.replicaStatus(store, p.ID)
					}
					list.Recordings = append(list.Recordings, p)
				}
			}
			if readErr != nil && readErr != io.EOF {
				list.Partial = true
			}
			if readErr != nil || len(list.Recordings) >= meetingmedia.MaxArchiveParts {
				if len(list.Recordings) >= meetingmedia.MaxArchiveParts {
					list.Partial = true
				}
				break
			}
		}
		file.Close()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(list)
}
