package sipserver

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
)

// Exercise the second dialog directly so the first packets can be sent from
// the phones as soon as ACK arrives, without waiting for the dialer to return.
func TestSIPCallbackAnswer(t *testing.T) {
	s := startCallbackTestServer(t, newVoiceTestStore(t))
	for _, tc := range []struct {
		name   string
		sdp    func(string) string
		cancel bool
		want   error
	}{
		{name: "FirstRTP"},
		{name: "MalformedSDP", sdp: func(string) string { return "invalid" }, want: errCallbackAudio},
		{name: "WrongCodec", sdp: func(s string) string { return strings.Replace(s, "RTP/AVP 0", "RTP/AVP 8", 1) }, want: errCallbackAudio},
		{name: "InvalidRTCP", sdp: func(s string) string { return s + "a=rtcp:0\r\n" }, want: errCallbackAudio},
		{name: "AnswerDuringCancel", cancel: true, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := newPhone(t, s, "102", "", "")
			caller := newPhone(t, s, "101", "", "")
			src := caller.conn.LocalAddr().String()
			uri, err := sourceURI(caller.number, src)
			if err != nil {
				t.Fatal(err)
			}
			peer := callPeer{uri: uri, identity: s.localIdentity(caller.number), source: src}
			relay, err := s.callbackRelay(callPeer{source: agent.conn.LocalAddr().String()}, peer)
			if err != nil {
				t.Fatal(err)
			}
			defer relay.close()
			agentAddr := advertisedAudio(t, relay.voiceSDP(0, "0 8", -1))
			if _, err := relay.rewrite(0, []byte(agent.sound())); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			type result struct {
				leg *callbackLeg
				err error
			}
			done := make(chan result, 1)
			go func() {
				b := &bridge{ended: make(chan bool, 1)}
				leg, _, _, err := s.dialCallbackLeg(ctx, b, relay, 1, peer, s.localIdentity("710"), "", "0")
				done <- result{leg, err}
			}()
			invite := caller.request(sip.INVITE)
			callerAddr := advertisedAudio(t, invite.Body())
			body := caller.sound()
			if tc.sdp != nil {
				body = tc.sdp(body)
			}
			if tc.cancel {
				caller.send(reply(invite, 180, "Ringing", "", ""))
				cancel()
				caller.send(reply(caller.request(sip.CANCEL), 200, "OK", "", ""))
			}
			answer := reply(invite, 200, "OK", "<sip:101@"+src+">", body)
			caller.send(answer)
			caller.request(sip.ACK)
			if tc.want == nil {
				checkCallbackFirstPackets(t, agent, caller, agentAddr, callerAddr)
				caller.send(caller.hangUpIncoming(invite, answer))
				caller.response(200)
			} else {
				caller.send(reply(caller.request(sip.BYE), 200, "OK", "", ""))
			}
			select {
			case got := <-done:
				if got.leg != nil {
					got.leg.close(s)
				}
				if !errors.Is(got.err, tc.want) || (got.leg == nil) != (tc.want != nil) {
					t.Fatalf("leg=%t, err=%v, want %v", got.leg != nil, got.err, tc.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("callback dial did not return")
			}
			if tc.want != nil {
				stream := &relay.ends[1].streams[0]
				stream.mu.Lock()
				defer stream.mu.Unlock()
				if stream.signaled.IsValid() {
					t.Fatal("invalid or cancelled answer installed a media destination")
				}
			}
		})
	}
}

func checkCallbackFirstPackets(t *testing.T, agent, caller *phone, agentAddr, callerAddr *net.UDPAddr) {
	t.Helper()
	send := func(from *phone, addr *net.UDPAddr, id uint32) []byte {
		t.Helper()
		p := rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: 0, SequenceNumber: 1, Timestamp: 160, SSRC: id},
			Payload: bytes.Repeat([]byte{byte(id)}, 160),
		}
		wire, err := p.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := from.rtp.WriteToUDP(wire, addr); err != nil {
			t.Fatal(err)
		}
		return wire
	}
	// Exactly one distinct datagram per direction. No retries or warm-up.
	toCaller := send(agent, agentAddr, 102)
	toAgent := send(caller, callerAddr, 101)
	receive := func(to *phone, want []byte) {
		t.Helper()
		buf := make([]byte, 1024)
		if err := to.rtp.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		n, _, err := to.rtp.ReadFromUDP(buf)
		if err != nil {
			t.Errorf("first RTP to %s: %v", to.number, err)
			return
		}
		if !bytes.Equal(buf[:n], want) {
			t.Errorf("wrong first packet to %s", to.number)
		}
	}
	receive(caller, toCaller)
	receive(agent, toAgent)
}
