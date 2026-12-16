// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"fmt"
	"math"
	"net"
	"os"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/meetings"
	"github.com/zaf/g711"
)

// TestSIPH323Echo waits for a local H.323 endpoint running an echo
// application via Asterisk. It is never dialled automatically.
func TestSIPH323Echo(t *testing.T) {
	if os.Getenv("TAYGA_TEST_H323") != "1" {
		t.Skip("requires isolated Asterisk H.323 echo trunk on 127.0.0.1:5070")
	}
	f := makeFixture(t, 6, true)
	c := loopback(t)
	offer := fmt.Sprintf("%sm=audio %d RTP/AVP 0\r\n", sipOffer, c.LocalAddr().(*net.UDPAddr).Port)
	trunk, err := f.server.negotiateSDP([]byte(offer), false)
	check(t, err)
	defer trunk.close()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	local, err := f.server.join(ctx, f.server.routes["7002"], trunk)
	check(t, err)
	defer local.leave()
	done := make(chan error, 1)
	go func() { done <- local.bridge(ctx) }()
	defer func() { cancel(); <-done }()
	t.Log("GATEWAY_READY 127.0.0.1:5068 extension 7001")
	var remote string
	for remote == "" {
		select {
		case <-ctx.Done():
			t.Fatal("no incoming call")
		case <-time.After(100 * time.Millisecond):
		}
		st, err := f.svc.State(ctx, f.guest, f.id, local.admission.Session, meetings.MediaState{Mic: true})
		check(t, err)
		for _, p := range st.Participants {
			if p.ID != local.admission.Session {
				remote = p.ID
			}
		}
	}
	dest := trunk.audio.conn.LocalAddr().(*net.UDPAddr)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for seq := 1; seq <= 180; seq++ {
		<-tick.C
		payload := make([]byte, frameSamples)
		start := (seq - 1) * frameSamples
		for i := range payload {
			payload[i] = g711.EncodeUlawFrame(int16(11000 * math.Sin(float64(start+i)*2*math.Pi*440/8000)))
		}
		sendPacket(t, c, dest, uint16(seq), 0, uint32(start), payload)
	}
	check(t, c.SetReadDeadline(time.Now().Add(250*time.Millisecond)))
	var raw [2048]byte
	heard := 0
	for {
		n, addr, e := c.ReadFromUDP(raw[:])
		if os.IsTimeout(e) {
			break
		}
		check(t, e)
		var p rtp.Packet
		check(t, p.Unmarshal(raw[:n]))
		if addr.String() == dest.String() && p.PayloadType == 0 && len(p.Payload) == frameSamples && level(0, 440, p.Payload) > 750 && level(0, 1250, p.Payload) < 400 {
			heard++
		}
	}
	t.Logf("H.323 through SIP and SFU, sent 180 440 Hz frames, received %d verified echoes", heard)
	check(t, f.svc.Leave(f.owner, f.id, remote))
	for end := time.Now().Add(4 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		f.server.mu.Lock()
		busy := f.server.busy["7001"]
		f.server.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(end) {
			t.Fatal("gateway did not initiate hangup")
		}
	}
	if heard < 30 {
		t.Fatal("H.323 echo missing")
	}
}
