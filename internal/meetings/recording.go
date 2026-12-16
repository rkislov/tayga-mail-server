// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"context"
	"net/http"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/storage"
)

// Persist intent before allowing a cluster worker to open any recording.
// A fresh owner poll confirms the committed intent using the same UUID.
type recordingState struct {
	Speech    bool   `json:"speech,omitempty"`
	GroupID   string `json:"group_id,omitempty"`
	Part      int    `json:"part,omitempty"`
	StartedMS int64  `json:"started_ms,omitempty"`
	Automatic bool   `json:"automatic,omitempty"`
	ID        string `json:"id"`
	Owner     string `json:"owner"`
	Layout    string `json:"layout"`
	Screen    string `json:"screen"`
	Status    string `json:"status"`
	Pending   bool   `json:"pending,omitempty"`
	Stopping  bool   `json:"stopping,omitempty"`
}

func (r recordingState) valid() bool {
	if r.ID == "" {
		return r == (recordingState{})
	}
	if r.GroupID != "" {
		if !validSnapshotID(r.GroupID) || r.Part < 1 || r.Part > meetingmedia.MaxArchiveParts || (r.Part == 1) != (r.GroupID == r.ID) || r.StartedMS <= 0 {
			return false
		}
	} else if r.Part != 0 || r.StartedMS != 0 || r.Automatic {
		return false
	}
	cmd := meetingmedia.RecordingCommand{Owner: r.Owner, Layout: r.Layout, Screen: r.Screen, Action: "status"}
	if !validSnapshotID(r.ID) || !validSnapshotID(r.Owner) || !cmd.Valid() || (r.Pending || r.Stopping) && r.Status != "recording" || r.Stopping && r.Pending {
		return false
	}
	switch r.Status {
	case "recording", "processing", "ready", "error", "unavailable":
		return true
	}
	return false
}

func newRecording(owner, layout, screen string, auto bool) recordingState {
	id := storage.NewID()
	return recordingState{ID: id, GroupID: id, Part: 1, StartedMS: time.Now().UnixMilli(), Owner: owner, Layout: layout, Screen: screen, Automatic: auto, Status: "recording", Pending: true}
}

// Keep one logical recording. Every replacement has its own output directory,
// even when two SFUs share a volume. Never repurpose the old part's ID.
func (r *meetingRoom) resumeRecording(id string, enabled bool) {
	rec := &r.record
	if rec.Owner != id {
		return
	}
	// Losing the recording node abandons this part even if no replacement
	// will be started (explicit stop, finalization or exhausted limit).
	if rec.GroupID != "" && (rec.Status == "recording" || rec.Status == "processing") {
		r.restores = append(r.restores, restorePart{ID: rec.ID, GroupID: rec.GroupID, Part: rec.Part})
	}
	if !enabled || rec.Status != "recording" || rec.Stopping || rec.GroupID == "" || rec.Part >= meetingmedia.MaxArchiveParts || len(r.restores) >= meetingmedia.MaxArchiveParts {
		r.interruptRecording(id)
		return
	}
	rec.ID = storage.NewID()
	rec.Part++
	rec.Pending = true
}

func (s *Service) recordRequest(r *meetingRoom, p *member, manage bool, input StateRequest) (recordingState, string, error) {
	next := r.record
	if input.RecordingAction == "" && (input.RecordingLayout != "" || input.RecordingScreen != "") {
		return next, "", ErrInvalid
	}
	if input.RecordingAction != "" && (!manage || !s.recordingEnabled || input.Restart || p.reconnect || input.AudioAssignment != nil) {
		return next, "", ErrInvalid
	}
	if !manage || input.Restart || p.reconnect {
		return next, "", nil
	}
	switch input.RecordingAction {
	case "start":
		if next.Status == "recording" || next.Status == "processing" {
			return next, "", nil
		}
		if len(r.restores) >= meetingmedia.MaxArchiveParts {
			return next, "", ErrLimit
		}
		next = newRecording(p.id, input.RecordingLayout, input.RecordingScreen, false)
		if next.Layout == "" {
			next.Layout = "grid"
		}
		if next.Screen == "" {
			next.Screen = "combined"
		}
		if !next.valid() {
			return next, "", ErrInvalid
		}
		if s.beforeJoin != nil {
			return next, "reserve", nil
		}
		return next, "start", nil
	case "stop":
		if next.Owner == p.id && next.Status == "recording" {
			next.Pending, next.Stopping = false, true
			return next, "stop", nil
		}
	case "":
		if next.Owner == p.id {
			if next.Pending && s.recordingEnabled {
				return next, "start", nil
			}
			if next.Status == "recording" && (!s.recordingEnabled || next.Stopping) {
				next.Pending, next.Stopping = false, true
				return next, "stop", nil
			}
			if next.Status == "recording" || next.Status == "processing" {
				return next, "status", nil
			}
		}
	default:
		return next, "", ErrInvalid
	}
	return next, "", nil
}

func (r recordingState) issue(ctx context.Context, c meetingmedia.Client, room, action, scope string) (recordingState, bool) {
	if action == "" || action == "reserve" {
		return r, false
	}
	call, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	var status meetingmedia.RecordingStatus
	cmd := meetingmedia.RecordingCommand{Action: action, Owner: r.Owner, Layout: r.Layout, Screen: r.Screen}
	if r.GroupID != "" {
		cmd.Scope, cmd.GroupID, cmd.Part, cmd.StartedMS, cmd.Automatic = scope, r.GroupID, r.Part, r.StartedMS, r.Automatic
	}
	if err := c.Call(call, http.MethodPut, room+"/recordings/"+r.ID, cmd, &status); err != nil {
		// Ambiguous response. Keep the public indicator and retry with the same
		// id. Never tear down a working call because the archive is unavailable.
		return r, true
	}
	next := r
	next.Pending, next.Stopping = false, false
	next.Status = status.Status
	next.Speech = status.Speech
	if !next.valid() {
		return r, true
	}
	return next, false
}

func (r *meetingRoom) interruptRecording(id string) {
	if r.record.Owner == id && (r.record.Status == "recording" || r.record.Status == "processing") {
		r.record.Pending, r.record.Stopping = false, false
		r.record.Status = "unavailable"
	}
}
