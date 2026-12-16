package main

import (
	"context"
	"errors"
	"slices"
	"time"
)

const meetingPageSize = 6
const meetingWindows = 100

func (m *conference) wakePoll() {
	select {
	case m.pollNow <- struct{}{}:
	default:
	}
}

func (m *conference) setLayout(size int) {
	if size != 0 && size != 50 && size != meetingWindows {
		return
	}
	m.page.Store(0)
	m.layout.Store(int32(size))
	m.design.Store(nil)
	m.wakePoll()
}

// A remote bundle has a stable local index, independent of the publisher's
// room slot. Skip the self-preview even if the user's actual slot is 0..5.
func (m *conference) displaySlot(position int) int {
	if position >= m.slot {
		return position + 1
	}
	return position
}

func (m *conference) requestState(parent context.Context, restart bool, selected []participant) (meetingState, error) {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	req := map[string]any{"mic": m.mic.Load() && !restart, "camera": m.camera.Load() && !restart, "screen": false}
	if restart {
		req["restart"] = true
	} else if action := m.recordCommand.Swap(nil); action != nil {
		req["recording_action"] = action.action
		if action.action == "start" {
			req["recording_layout"] = action.layout
			req["recording_screen"] = action.screen
		}
	}
	if m.admitted.Room.Stage > 20 {
		slots := make([]int, len(selected))
		for i, p := range selected {
			slots[i] = p.Slot
		}
		req["subscriptions"] = slots
	}
	var s meetingState
	err := m.c.callContext(ctx, "POST", m.path+"/state", req, &s)
	if err != nil && req["recording_action"] != nil && ctx.Err() == nil {
		// If a server rejects recording, check the session without the
		// command. Never repeat a start after an ambiguous response.
		delete(req, "recording_action")
		delete(req, "recording_layout")
		delete(req, "recording_screen")
		s = meetingState{}
		err = m.c.callContext(ctx, "POST", m.path+"/state", req, &s)
		if err == nil && s.RecordingStatus == "" {
			s.RecordingStatus = "error"
		}
	}
	return s, err
}

func (m *conference) selection(all []participant, layout int, speaker string) ([]participant, int, int) {
	others := make([]participant, 0, len(all))
	var screen, active participant
	for _, p := range all {
		if p.Slot >= 0 && p.Slot < m.admitted.Room.Stage && p.Slot != m.slot {
			others = append(others, p)
			if p.Screen && screen.ID == "" {
				screen = p
			}
			if p.ID == speaker {
				active = p
			}
		}
	}
	size := meetingPageSize
	switch layout {
	case 50:
		size = 49 // The local tile is equal to the remote tiles.
	case meetingWindows:
		size = meetingWindows
		// Fill the grid with real cameras before audio-only participants.
		slices.SortStableFunc(others, func(a, b participant) int {
			if a.Camera == b.Camera {
				return 0
			}
			if a.Camera {
				return -1
			}
			return 1
		})
	}
	// Keep the screen on lane 0. In speaker mode reserve a position for
	// the active camera, even if the speaker is on a different page.
	fixed := make([]participant, 0, 2)
	if layout == 0 {
		if screen.ID != "" {
			fixed = append(fixed, screen)
		}
		if active.ID != "" && active.ID != screen.ID {
			fixed = append(fixed, active)
		}
		others = slices.DeleteFunc(others, func(p participant) bool {
			return p.ID != "" && (p.ID == screen.ID || p.ID == active.ID)
		})
		size -= len(fixed)
	}
	pages := max(1, (len(others)+size-1)/size)
	requested := m.page.Load()
	page := min(max(0, int(requested)), pages-1)
	start := page * size
	selected := append(fixed, others[start:min(start+size, len(others))]...)
	if layout != 0 {
		for i, p := range selected {
			if p.Screen {
				selected[i], selected[0] = selected[0], selected[i]
				break
			}
		}
	}
	return selected, page, pages
}

func sameSource(a, b participant) bool { return a.Slot == b.Slot && a.ID == b.ID }

func (m *conference) syncMeeting(ctx context.Context, restart bool) (meetingState, error) {
	state, err := m.requestState(ctx, restart, m.selected)
	if err != nil || state.Reconnect {
		return state, err
	}
	layout := int(m.layout.Load())
	design := m.design.Load()
	var tiles, next []participant
	var page, pages int
	if design != nil {
		layout = designLayout
		tiles, page, pages = design.arrange(state.Participants, m.slot, int(m.page.Load()), state.ActiveSpeaker)
		next = m.designSources(tiles)
	} else if m.admitted.Room.Stage > 20 {
		next, page, pages = m.selection(state.Participants, layout, state.ActiveSpeaker)
	}
	if m.admitted.Room.Stage <= 20 {
		state.layout, state.design, state.catalog, state.tiles = layout, design, state.Participants, tiles
		state.page, state.pages = page, pages
		return state, nil
	}
	if !slices.EqualFunc(m.selected, next, sameSource) {
		// Never label a previous source with the new name before the SFU has
		// acknowledged this precise ordering.
		m.switching.Store(true)
		recordError := state.RecordingStatus == "error"
		state, err = m.requestState(ctx, false, next)
		if err != nil || state.Reconnect {
			return state, err
		}
		m.selected = next
		if recordError {
			state.RecordingStatus = "error"
		}
	}
	visible := make([]participant, 0, len(m.selected)+1)
	bySlot := make(map[int]participant, len(state.Participants))
	for _, p := range state.Participants {
		if p.Slot == m.slot {
			visible = append(visible, p)
		}
		bySlot[p.Slot] = p
	}
	for i, selected := range m.selected {
		if p, ok := bySlot[selected.Slot]; ok && sameSource(p, selected) {
			p.Slot = m.displaySlot(i)
			p.Screen = p.Screen && i == 0
			visible = append(visible, p)
		}
	}
	for i, seat := range tiles {
		if seat.Slot < 0 {
			continue
		}
		tiles[i] = participant{Slot: -1, Name: "Ожидание"}
		for _, p := range visible {
			if p.ID == seat.ID {
				tiles[i] = p
				break
			}
		}
	}
	state.layout, state.design, state.catalog, state.tiles = layout, design, state.Participants, tiles
	state.Participants = visible
	state.page, state.pages = page, pages
	return state, nil
}

// A lane can begin receiving a replacement before the HTTP response
// arrives. The mix is independent of page changes and keeps playing.
func (m *conference) confirmPage() {
	if !m.switching.Load() {
		return
	}
	for i := range meetingWindows {
		slot := m.displaySlot(i)
		m.frames.forget(stream{slot, false})
		m.frames.forget(stream{slot, true})
	}
	m.switching.Store(false)
}

func (m *conference) playMeeting(out, in []byte, frames uint32) {
	m.audio.play(out, in, frames)
}

func finalMeetingError(err error) bool {
	var code statusError
	return errors.As(err, &code) && code >= 400 && code < 500 && code != 408 && code != 409 && code != 429
}

// Keep a working media connection through a transient signaling failure.
func (m *conference) pollWithRetry(parent context.Context) (meetingState, error) {
	ctx, cancel := context.WithTimeout(parent, 16*time.Second)
	defer cancel()
	for attempt := 0; ; attempt++ {
		state, err := m.pollState(ctx)
		if err == nil || finalMeetingError(err) || attempt >= 2 {
			return state, err
		}
		select {
		case <-ctx.Done():
			return meetingState{}, ctx.Err()
		case <-time.After(time.Second / 2 << attempt):
		}
	}
}

// The outer meeting context owns the authenticated session and its single
// eventual DELETE. Per-transport cancellation stops capture immediately.
func (m *conference) recoverPeer(parent context.Context) (*conference, error) {
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var state meetingState
		var err error
		if hint := m.resume.Swap(nil); hint != nil {
			state = *hint
		} else {
			state, err = m.requestState(ctx, true, nil)
		}
		if err == nil && state.Reconnect {
			a := m.admitted
			a.Servers = state.Servers
			var next *conference
			next, err = m.c.openMedia(ctx, m.path, a)
			if err == nil {
				next.cc.choose(m.cc.language())
				next.page.Store(m.page.Load())
				next.layout.Store(m.layout.Load())
				next.design.Store(m.design.Load())
				return next, nil
			}
		} else if err == nil {
			return nil, lostMedia
		}
		if finalMeetingError(err) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second / 2 << min(attempt, 2)):
		}
	}
}
