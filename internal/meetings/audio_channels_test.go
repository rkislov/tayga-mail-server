// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"errors"
	"net/http"
	"testing"

	"github.com/tayga/tms/internal/meetingmedia"
)

type audioTransport struct {
	base         http.RoundTripper
	speaker, got string
}

func (a *audioTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := a.base.RoundTrip(req)
	if err == nil {
		a.got = req.Header.Get(meetingmedia.AudioHeader)
		res.Header.Set(meetingmedia.AudioHeader, a.got)
		res.Header.Set(meetingmedia.SpeakerHeader, a.speaker)
	}
	return res, err
}

func TestMeetingAudioAssignmentAndSnapshot(t *testing.T) {
	s, ends := recoveryService(t, 500)
	s.roomCapacity = 500
	transport := &audioTransport{base: ends[0]}
	s.nodes[0].client.HTTP.Transport = transport
	host, r, h := recoveryRoom(t, s)
	user := Account{TenantID: "t", UserID: "guest"}
	other, err := s.Join(user, r.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []int{-1, 1, 7, 51, 101} {
		if _, err := s.NegotiateWindows(t.Context(), user, r.id, other.Session, "sdp", invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid %d: %v", invalid, err)
		}
	}
	if _, err := s.NegotiateWindows(t.Context(), user, r.id, other.Session, "sdp", 100); err != nil {
		t.Fatal(err)
	}
	slots := make(SubscriptionSlots, 100)
	for i := range slots {
		slots[i] = i + 2
	}
	if _, err = s.Sync(t.Context(), host, r.id, h.Session, StateRequest{Subscriptions: slots}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("legacy allowed 100: %v", err)
	}
	transport.speaker = other.Session
	state, err := s.Sync(t.Context(), user, r.id, other.Session, StateRequest{MediaState: MediaState{Mic: true}, Subscriptions: slots})
	if err != nil || state.ActiveSpeaker != other.Session || state.CanManageAudio || state.Participants[0].AudioChannels != nil {
		t.Fatalf("100: %+v %v", state, err)
	}
	var one, ten, out uint16 = 1, 512, 1024
	assign := &AudioAssignment{Target: other.Session, Send: &ten, Listen: &one}
	if _, err = s.Sync(t.Context(), user, r.id, other.Session, StateRequest{AudioAssignment: assign}); !errors.Is(err, ErrInvalid) {
		t.Fatal("attendee changed channels", err)
	}
	for _, invalid := range []*AudioAssignment{{Target: "*", Send: &out, Listen: &one}, {Target: "*", Send: &one}, {Target: "unknown", Send: &one, Listen: &one}} {
		if _, err = s.Sync(t.Context(), host, r.id, h.Session, StateRequest{AudioAssignment: invalid}); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid routing", err)
		}
	}
	state, err = s.Sync(t.Context(), host, r.id, h.Session, StateRequest{AudioAssignment: assign})
	if err != nil || !state.CanManageAudio || state.ActiveSpeaker != "" || state.Participants[1].AudioChannels.Send != 512 {
		t.Fatal(state, err)
	}
	saved := snapshotBytes(t, r)
	restored, err := s.isolated(t.Context()).decodeClusterRoom(saved, r.tenant, r.id, r.owner)
	if err != nil || restored.members[other.Session].channels.Send != 512 || restored.members[other.Session].windows != 100 {
		t.Fatal("lost assignment", err)
	}
	if _, err = s.Sync(t.Context(), user, r.id, other.Session, StateRequest{Subscriptions: slots}); err != nil || transport.got != "512/1" {
		t.Fatal("lease mask", transport.got, err)
	}
	assign.Target = "*"
	assign.Listen = &ten
	state, err = s.Sync(t.Context(), host, r.id, h.Session, StateRequest{AudioAssignment: assign})
	if err != nil || state.Participants[0].AudioChannels.Listen != 512 || state.Participants[1].AudioChannels.Listen != 512 {
		t.Fatal("all participants", err)
	}
	transport.speaker = "unknown"
	if state, err = s.State(t.Context(), host, r.id, h.Session, MediaState{}); err != nil || state.ActiveSpeaker != "" {
		t.Fatal("unknown speaker", state, err)
	}
	if state, err = s.Sync(t.Context(), user, r.id, other.Session, StateRequest{Restart: true}); err != nil || !state.Reconnect {
		t.Fatal("restart", err)
	}
	if _, err = s.NegotiateWindows(t.Context(), user, r.id, other.Session, "new offer", 100); err != nil || transport.got != "512/512" {
		t.Fatal("lost mask after re-offer", transport.got, err)
	}
}
