// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/pion/rtp"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tayga/tms/internal/gatewayctl"
)

// The external fixture listens on 127.0.0.2:1720 with H323Plus. No real numbers.
func TestOutgoingH323(t *testing.T) {
	if os.Getenv("TAYGA_TEST_H323_DIAL") != "1" {
		t.Skip("requires isolated H.323 terminal")
	}
	var web *httptest.Server
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	f := makeVideoRooms(t, 8, true, ff, 1, func(w *httptest.Server, c *Config) {
		web = w
		c.HDPorts = 2
		c.AudioHelper = os.Getenv("TAYGA_TEST_AUDIO")
		p := gatewayctl.Policy{ID: "video", Name: "Local H.323", Protocol: "h323", Enabled: true, Routes: []gatewayctl.Route{
			{Number: "7002", Room: c.Routes[1].Room, Enabled: true, Video: true, Targets: []string{"8201@127.0.0.2", "8202@127.0.0.2"}},
		}}
		var result struct{ Key string }
		check(t, json.Unmarshal(gwAPI(t, w, os.Getenv("GATEWAY_TEST_A"), "PUT", adminPath, map[string]any{"policy": p}, 200), &result))
		key := filepath.Join(t.TempDir(), "control")
		check(t, os.WriteFile(key, []byte(result.Key), 0600))
		c.Control = &Control{ID: "video", Protocol: "h323", KeyFile: key}
	})[0]
	f.source = "7001"
	f.guest = f.owner // the fixture publishes as the organizer on 7001
	owner, _, audio := testVideoSource(t, f, ff, 8)
	check(t, owner.poll(t.Context()))
	path := "/api/v1/vks/sfu/" + owner.path + "/dial"
	api := func(data map[string]string, code int) []byte {
		return gwAPI(t, web, os.Getenv("GATEWAY_TEST_A"), "POST", path, data, code)
	}
	list := func() []byte { return api(map[string]string{"action": "list"}, 200) }
	waitGateway(t, func() bool { return bytes.Contains(list(), []byte("\"online\":true")) })
	cmd := map[string]string{"action": "dial", "gateway": "video", "number": "7002", "target": "8203@127.0.0.2"}
	api(cmd, 404)
	cmd["target"] = "8202@127.0.0.2" // enrolled on the server only, denied locally
	api(cmd, 202)
	waitGateway(t, func() bool { return bytes.Contains(list(), []byte("\"failed\"")) })
	cmd["target"] = "8201@127.0.0.2"
	var call gatewayctl.Call
	check(t, json.Unmarshal(api(cmd, 202), &call))
	waitGateway(t, func() bool { return bytes.Contains(list(), []byte("\"connected\"")) })
	if len(f.server.hdPorts) != 2 || len(f.server.transcodes) != 1 {
		t.Fatal("missing video session")
	}
	t.Log("H323_CONNECTED")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = owner.publishVoice(ctx) }()
	go func() { _ = owner.playVoice(ctx) }()
	var hits atomic.Int32
	go func() {
		var buf [1024]byte
		var p rtp.Packet
		for ctx.Err() == nil {
			n, _, e := audio.ReadFromUDP(buf[:])
			if e != nil {
				return
			}
			if p.Unmarshal(buf[:n]) == nil && level(0, 700, p.Payload) > 500 {
				hits.Add(1)
			}
		}
	}()
	frame := videoFrame(t, ff, vp8Codec, "red")
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	dst := owner.trunk.audio.conn.LocalAddr().(*net.UDPAddr)
	for n := uint16(1); n <= 215; n++ {
		<-tick.C
		sendPacket(t, audio, dst, n, 0, uint32(n)*160, tone(0, 700))
		if n*15/50 != (n-1)*15/50 {
			sendToSFU(t, owner.camera, n*15/50, frame)
		}
	}
	t.Logf("verified H.323 echo packets %d", hits.Load())
	if hits.Load() < 20 {
		t.Error("missing H.323 audio echo")
	}
	api(map[string]string{"action": "stop", "gateway": "video", "number": "7002", "id": call.ID}, 200)
	waitGateway(t, func() bool { return len(f.server.hdPorts) == 1 && len(f.server.transcodes) == 0 })
	t.Log("H323_RELEASED")
}
