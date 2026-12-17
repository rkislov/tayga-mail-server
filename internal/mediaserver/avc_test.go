// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"testing"

	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/rtc"
)

func TestAVCConsumerPolicy(t *testing.T) {
	room := &conference{stageSize: 6, peers: map[string]*peer{"a": {slot: 0, cameraFormats: rtc.CameraSet{AVC: true}, pc: &webrtc.PeerConnection{}}}}
	room.updateRoutes()
	if room.requiresVP8(room.routes.Load(), false) {
		t.Fatal("no VP8 consumer")
	}
	if !room.requiresVP8(room.routes.Load(), true) {
		t.Fatal("AVC-only gateway must not receive HEVC")
	}
	room.peers["a"].cameraFormats.HEVC = true
	room.updateRoutes()
	if room.requiresVP8(room.routes.Load(), true) {
		t.Fatal("compatible HEVC viewer")
	}

	room.peers["viewer"] = &peer{slot: -1, pc: &webrtc.PeerConnection{}}
	room.updateRoutes()
	if !room.requiresVP8(room.routes.Load(), false) {
		t.Fatal("legacy viewer needs VP8")
	}
	delete(room.peers, "viewer")
	room.updateRoutes()
	routes := room.routes.Load()
	job := &recordJob{}
	job.status.Store("recording")
	room.recording.current.Store(job)
	if !room.requiresVP8(routes, false) {
		t.Fatal("archive needs VP8")
	}
	job.status.Store("processing")
	if room.requiresVP8(routes, false) {
		t.Fatal("completed recording is not consuming video")
	}
	if !room.requiresVP8(&routeTable{links: []*cascadeStream{{}}}, false) || !room.requiresVP8(&routeTable{bridges: []*bridgeOutlet{{}}}, false) {
		t.Fatal("relays require VP8")
	}
}
