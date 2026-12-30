// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/meetingmedia"
)

type roomRecorder struct{ current atomic.Pointer[recordJob] }
type recordStore struct {
	summaryModel, classifier string
	speech, speechModel      string
	wakeReplica              chan struct{}
	compressAudio            bool
	width, height, kbps      int
	dir, ffmpeg              string
	limit, retention         time.Duration
	jobs                     sync.WaitGroup
	ctx                      context.Context
	cancel                   context.CancelFunc
	slots                    chan struct{}
}

type recordFrame struct {
	name         string
	at           time.Duration
	id, speaker  string
	slot, medium int
	version      uint64
	seq          uint16
	timestamp    uint32
	marker       bool
	payload      []byte
}

type recordJob struct {
	mediaOffset    atomic.Int64
	live           *liveSender
	store          *recordStore
	id, room, path string
	command        meetingmedia.RecordingCommand
	started        time.Time
	limit          time.Duration
	ownerSlot      int
	inbox          chan recordFrame
	stop           chan struct{}
	once           sync.Once
	failed         atomic.Bool
	status         atomic.Value
}

func openRecordStore(options Options) (*recordStore, error) {
	if options.RecordAudio != "" && options.RecordAudio != "wav" && options.RecordAudio != "aac" {
		return nil, errors.New("recording audio must be aac or wav")
	}
	if err := validateGigaAM(options.RecordSpeech, options.RecordSpeechModel); err != nil {
		return nil, err
	}
	if options.RecordClassifier != "" {
		if options.RecordSpeech == "" || !filepath.IsAbs(options.RecordClassifier) {
			return nil, errors.New("recording classifier requires speech and an absolute executable")
		}
		st, err := os.Stat(options.RecordClassifier)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 {
			return nil, errors.New("recording classifier unavailable")
		}
	}
	if options.RecordDir == "" {
		if options.RecordSpeech != "" || options.RecordSpeechModel != "" || options.RecordLiveReplica {
			return nil, errors.New("speech or live replication requires a recording directory")
		}
		return nil, nil
	}
	if !filepath.IsAbs(options.RecordDir) || options.RecordLimit < 0 || options.RecordLimit > 2*time.Hour || options.RecordRetention < 0 {
		return nil, errors.New("invalid recording directory or time limits")
	}
	if err := os.MkdirAll(options.RecordDir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(options.RecordDir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("recording directory must be private (0700)")
	}
	if options.RecordLimit == 0 {
		options.RecordLimit = 2 * time.Hour
	}
	if options.RecordFFmpeg == "" {
		options.RecordFFmpeg = "ffmpeg"
	}
	tool, err := exec.LookPath(options.RecordFFmpeg)
	if err != nil || !filepath.IsAbs(tool) {
		return nil, errors.New("recording requires an installed FFmpeg executable")
	}
	height := options.RecordHeight
	if height == 0 {
		height = 720
	}
	if height != 360 && height != 720 && height != 1080 && height != 2160 {
		return nil, errors.New("recording height must be 360, 720, 1080 or 2160")
	}
	kbps := options.RecordKbps
	if kbps == 0 {
		kbps = map[int]int{360: 700, 720: 1800, 1080: 3500, 2160: 12000}[height]
	}
	if kbps < 128 || kbps > 50000 {
		return nil, errors.New("recording bitrate must be between 128 and 50000 kbps")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &recordStore{width: height * 16 / 9, height: height, kbps: kbps, dir: options.RecordDir, ffmpeg: tool, limit: options.RecordLimit, retention: options.RecordRetention, ctx: ctx, cancel: cancel, slots: make(chan struct{}, 4)}
	s.summaryModel, s.classifier = options.SummaryModel, options.RecordClassifier
	s.speech, s.speechModel = options.RecordSpeech, options.RecordSpeechModel
	s.compressAudio = options.RecordAudio == "aac"
	s.wakeReplica = make(chan struct{}, 1)
	s.jobs.Go(s.recoverArchives)
	if s.retention > 0 {
		s.jobs.Go(func() {
			t := time.NewTicker(time.Hour)
			defer t.Stop()
			for {
				s.expire(time.Now())
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		})
	}
	return s, nil
}

func (s *recordStore) wakeReplication() {
	select {
	case s.wakeReplica <- struct{}{}:
	default:
	}
}

func (s *recordStore) expire(now time.Time) {
	entries, _ := os.ReadDir(s.dir)
	for _, entry := range entries {
		if !entry.IsDir() || !validID(entry.Name()) {
			continue
		}
		path := filepath.Join(s.dir, entry.Name())
		marker, err := os.Lstat(filepath.Join(path, ".tayga-recording-complete"))
		if err == nil && marker.Mode().IsRegular() && marker.Size() == int64(len(entry.Name())) && s.retention > 0 && now.Sub(marker.ModTime()) >= s.retention {
			if data, readErr := os.ReadFile(filepath.Join(path, ".tayga-recording-complete")); readErr == nil && string(data) == entry.Name() {
				_ = os.RemoveAll(path)
			}
		}
	}
}

func (s *recordStore) Close() {
	if s == nil {
		return
	}
	s.cancel()
	s.jobs.Wait()
}

func (j *recordJob) state() string { return j.status.Load().(string) }
func (j *recordJob) finish() {
	j.once.Do(func() { j.status.Store("processing"); close(j.stop) })
}
func (r *conference) stopOwnerRecording(id string) {
	if j := r.recording.current.Load(); j != nil && j.command.Owner == id {
		j.finish()
	}
}
func (r *conference) finishRecording() {
	if j := r.recording.current.Load(); j != nil {
		j.finish()
	}
}

// The HTTP request contains no filenames, URLs or encoder arguments.
// The SFU accepts only a fenced coordinator and a current local owner session.
func (n *Node) serveRecording(w http.ResponseWriter, req *http.Request, room, id string) {
	if req.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var cmd meetingmedia.RecordingCommand
	d := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1024))
	d.DisallowUnknownFields()
	g, ok := readGeneration(req.Header)
	if !ok || d.Decode(&cmd) != nil || d.Decode(new(any)) != io.EOF || !validID(cmd.Owner) || !cmd.Valid() || cmd.GroupID != "" && (cmd.Part == 1) != (id == cmd.GroupID) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	n.mu.Lock()
	if err := n.acceptGeneration(room, g); err != nil {
		n.mu.Unlock()
		generationError(w, err)
		return
	}
	r := n.rooms[room]
	if r == nil || r.peers[cmd.Owner] == nil || r.peers[cmd.Owner].pc == nil || r.peers[cmd.Owner].slot < 0 {
		n.mu.Unlock()
		g.acknowledge(w.Header())
		http.NotFound(w, req)
		return
	}
	status := n.controlRecording(r, id, cmd)
	n.mu.Unlock()
	g.acknowledge(w.Header())
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(meetingmedia.RecordingStatus{Status: status, Speech: status == "recording" && n.recorder != nil && n.recorder.speech != ""})
}

// Called under Node.mu. Disk writes, codecs and finalization stay off
// the signaling path. Retrying a start never opens a second recording.
func (n *Node) controlRecording(r *conference, id string, cmd meetingmedia.RecordingCommand) string {
	s := n.recorder
	if s == nil {
		return "unavailable"
	}
	if old := r.recording.current.Load(); old != nil {
		if old.id == id && old.command.Owner == cmd.Owner {
			if old.command.Scope != cmd.Scope || old.command.GroupID != cmd.GroupID || old.command.Part != cmd.Part {
				return "unavailable"
			}
			if cmd.Action == "stop" {
				old.finish()
			}
			return old.state()
		}
		continuation := cmd.GroupID != "" && old.command.GroupID == cmd.GroupID && old.command.Scope == cmd.Scope && old.command.Owner == cmd.Owner && cmd.Part > old.command.Part
		if old.state() == "recording" || old.state() == "processing" && !continuation {
			return "unavailable"
		}
	}
	if cmd.Action != "start" {
		return "error"
	}
	started := time.Now()
	limit := s.limit
	if cmd.StartedMS > 0 {
		// A node move never grants an extra recording interval.
		limit = min(limit, time.UnixMilli(cmd.StartedMS).Add(limit).Sub(started))
		if limit <= 0 {
			return "unavailable"
		}
	}
	select {
	case s.slots <- struct{}{}:
	default:
		return "unavailable"
	}
	j := &recordJob{store: s, id: id, room: r.id, path: filepath.Join(s.dir, id), command: cmd, started: started, limit: limit, ownerSlot: r.peers[cmd.Owner].slot, inbox: make(chan recordFrame, 2048), stop: make(chan struct{})}
	j.status.Store("recording")
	r.recording.current.Store(j)
	s.jobs.Go(func() {
		defer func() {
			for len(j.inbox) > 0 {
				<-j.inbox
			}
			<-s.slots
		}()
		if j.command.GroupID != "" {
			j.live = n.newLiveSender()
			defer j.live.close()
		}
		if err := j.capture(r); err != nil {
			j.finish()
			j.status.Store("error")
			return
		}
		j.status.Store("ready")
	})
	return "recording"
}

func (r *conference) recordRTP(id string, slot, media int, version uint64, packet *rtp.Packet) {
	j := r.recording.current.Load()
	if j == nil || j.state() != "recording" || len(packet.Payload) == 0 || len(packet.Payload) > maxRTPSize {
		return
	}
	routes := r.routes.Load()
	p := routes.stages[slot]
	owner := routes.stages[j.ownerSlot]
	if p == nil || p.id != id || owner == nil || owner.id != j.command.Owner {
		return
	}
	if media == audioMedia && p.channels.Load().Effective().Send&owner.channels.Load().Effective().Listen == 0 {
		return
	}
	elapsed := time.Since(j.started)
	// The recording policy clock starts at admission. The media timeline
	// starts at the first authorised RTP packet, after signalling and ICE.
	// Use a single offset for every microphone, camera and presentation.
	j.mediaOffset.CompareAndSwap(0, max(1, elapsed.Nanoseconds()))
	f := recordFrame{id: id, name: p.name, slot: slot, medium: media, version: version, at: max(0, elapsed-time.Duration(j.mediaOffset.Load())), speaker: r.activeSpeaker(owner), seq: packet.SequenceNumber, timestamp: packet.Timestamp, marker: packet.Marker, payload: append([]byte(nil), packet.Payload...)}
	select {
	case j.inbox <- f:
	default:
		// Never block a live publisher or silently certify a damaged capture.
		j.failed.Store(true)
		j.finish()
	}
}

func (j *recordJob) mediaStart() time.Time {
	return j.started.Add(time.Duration(j.mediaOffset.Load()))
}
func (j *recordJob) mediaDuration() time.Duration {
	offset := time.Duration(j.mediaOffset.Load())
	if offset == 0 {
		return 0
	}
	return max(0, min(j.limit, time.Since(j.started))-offset)
}
