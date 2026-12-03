package flowsync

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/tayga/tms/internal/storage"
)

// A quiet proof belongs only to one in-flight Ping. No acknowledged state,
// item maps, permissions, or proofs are retained across requests/backends.
type calendarPingProof struct {
	revision        string
	stateVersion    string
	state           [32]byte
	viewer, version string
	window          calendarPingWindow
}
type calendarPingWindow struct{ built, until time.Time }
type calendarPingWindowKey struct{}

func newCalendarPingWindow(now time.Time) calendarPingWindow {
	now = now.UTC()
	return calendarPingWindow{built: now, until: time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)}
}
func (w *calendarPingWindow) limit(at time.Time) {
	if at.Before(w.until) {
		w.until = at.UTC()
	}
}
func (w calendarPingWindow) valid(now time.Time) bool {
	now = now.UTC()
	return !now.Before(w.built) && now.Before(w.until)
}

// Month filters can jump backwards at midnight (AddDate normalization). Within
// the current UTC day the cutoff advances linearly; midnight always rebuilds.
func (w *calendarPingWindow) event(o *storage.CalendarObject, p syncPreferences) {
	if p.Filter == 0 {
		return
	}
	cutoff := filterCutoff(p.Filter, w.built)
	if cutoff.IsZero() {
		w.limit(w.built)
		return
	}
	if o.DTEnd != nil && !o.DTEnd.Before(cutoff) {
		w.limit(w.built.Add(o.DTEnd.Sub(cutoff)))
	}
}
func (w *calendarPingWindow) links(links []storage.CalendarAttachmentLink) {
	for _, link := range links {
		token := calendarDownloadToken(link.URL)
		payload, _, ok := strings.Cut(token, ".")
		raw, err := base64.RawURLEncoding.DecodeString(payload)
		var claim struct{ Expires int64 }
		if !ok || err != nil || json.Unmarshal(raw, &claim) != nil || claim.Expires == 0 {
			w.limit(w.built)
			continue
		}
		w.limit(time.Unix(claim.Expires, 0))
	}
}

func hasPingChanges(previous, current map[string]string) bool {
	if len(previous) != len(current) {
		return true
	}
	for id, hash := range current {
		if old, ok := previous[id]; !ok || old != hash {
			return true
		}
	}
	return false
}

type pingStateReadError struct{ err error }

func (e *pingStateReadError) Error() string { return e.err.Error() }
func (e *pingStateReadError) Unwrap() error { return e.err }

func (h *easHandler) pingCollectionChanged(ctx context.Context, u *storage.User, dev *storage.FlowSyncDevice, id string, proofs map[string]calendarPingProof) (bool, error) {
	proof, hadProof := proofs[id]
	version, _ := ctx.Value(easVersionKey{}).(string)
	proofContext := hadProof && proof.viewer == u.Email && proof.version == version && proof.window.valid(time.Now())
	stateReader, hasStateVersion := h.store.(storage.FlowSyncStateVersionReader)
	var raw, stateVersion string
	var stateHash [32]byte
	loaded := false
	loadState := func() error {
		var err error
		if hasStateVersion {
			raw, stateVersion, err = stateReader.FlowSyncStateWithVersion(ctx, u.ID, dev.ID, id)
		}
		if !hasStateVersion || err != nil {
			stateVersion = ""
			raw, err = h.store.GetFlowSyncState(ctx, u.ID, dev.ID, id)
		}
		if err != nil {
			return &pingStateReadError{err}
		}
		stateHash = sha256.Sum256([]byte(raw))
		loaded = true
		return nil
	}
	sameVersion := false
	if proofContext && hasStateVersion && proof.stateVersion != "" {
		token, e := stateReader.FlowSyncStateVersion(ctx, u.ID, dev.ID, id)
		sameVersion = e == nil && token != "" && token == proof.stateVersion
	}
	if !sameVersion {
		if err := loadState(); err != nil {
			return false, err
		}
	}
	kind, err := h.resolveCollection(ctx, u.ID, id)
	if err != nil {
		return false, err
	}
	reader, supported := h.store.(storage.CalendarPingRevisionReader)
	var before string
	if supported && kind == kindCalendar {
		before, err = reader.CalendarPingRevision(ctx, u.ID, id)
		if err != nil {
			before = ""
		}
	}
	if proofContext && proof.window.valid(time.Now()) && before != "" && proof.revision == before {
		if sameVersion {
			return false, nil
		}
		if loaded && proof.state == stateHash {
			// Representation-only compaction still reconstructs identical bytes. The
			// atomic read gives the matching version, without rebuilding the calendar.
			proof.stateVersion = stateVersion
			proofs[id] = proof
			return false, nil
		}
	}
	delete(proofs, id)
	if !loaded {
		if err = loadState(); err != nil {
			return false, err
		}
	}
	state := collectionState{Items: map[string]string{}}
	if raw != "" {
		if err = json.Unmarshal([]byte(raw), &state); err != nil {
			return false, &pingStateReadError{err}
		}
	}
	window := newCalendarPingWindow(time.Now())
	snapshotCtx := context.WithValue(ctx, preferencesKey{}, state.Preferences)
	if kind == kindCalendar && before != "" {
		snapshotCtx = context.WithValue(snapshotCtx, calendarPingWindowKey{}, &window)
	}
	current, previous, err := h.collectionSnapshot(snapshotCtx, u, id, state)
	if err != nil {
		return false, err
	}
	if hasPingChanges(previous, current) {
		return true, nil
	}
	if before != "" && window.valid(time.Now()) {
		after, e := reader.CalendarPingRevision(ctx, u.ID, id)
		if e == nil && after == before {
			if stateVersion != "" {
				afterState, e := stateReader.FlowSyncStateVersion(ctx, u.ID, dev.ID, id)
				if e != nil || afterState != stateVersion {
					return false, nil
				}
			}
			window.built = time.Now().UTC()
			if !window.valid(window.built) {
				return false, nil
			}
			proofs[id] = calendarPingProof{revision: after, state: stateHash, stateVersion: stateVersion, viewer: u.Email, version: version, window: window}
		}
	}
	return false, nil
}
