package sipserver

import (
	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"io"
	"log/slog"
	"net/netip"
	"testing"
	"time"
)

func TestWebPhoneTransfer(t *testing.T) {
	for _, test := range []struct {
		name   string
		sender int
		optIn  bool
	}{{"outbound", 0, true}, {"inbound", 1, true}, {"legacy", 0, false}} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			st := newVoiceTestStore(t)
			tenant, err := st.CreateTenant(ctx, "transfer")
			if err != nil {
				t.Fatal(err)
			}
			dom, err := st.CreateDomain(ctx, tenant.ID, "transfer.test")
			if err != nil {
				t.Fatal(err)
			}
			s, err := Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0", WebRTC: &config.SIPWebRTCConfig{Listen: "127.0.0.1:0"}}, "sip.test", st, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var people [3]*storage.User
			var sessions [3]string
			do := func(i int, r WebRequest) WebState {
				t.Helper()
				r.Session = sessions[i]
				state, err := s.WebPhone(ctx, people[i], r)
				if err != nil {
					t.Fatal(i, r.Action, err)
				}
				return state
			}
			for i, n := range []string{"101", "102", "103"} {
				u, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: dom.ID, Email: n + "@transfer.test", LocalPart: n, Enabled: true})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = Provision(ctx, st, u, n); err != nil {
					t.Fatal(err)
				}
				people[i] = u
				start := do(i, WebRequest{Action: "start", AcceptTransfer: test.optIn})
				sessions[i] = start.Session
				if !start.Transfer {
					t.Fatal("missing capability")
				}
			}
			wait := func(i int, state string) *WebCallState {
				t.Helper()
				for range 500 {
					c := do(i, WebRequest{Action: "status"}).Call
					if c != nil && c.State == state {
						return c
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatalf("phone %d never %s", i, state)
				return nil
			}
			connect := func(i int, r WebRequest) {
				peer := newWebTestPeer(t)
				r.Offer = peer.offer
				peer.accept(t, do(i, r).Answer)
			}
			connect(0, WebRequest{Action: "dial", Number: "102"})
			connect(1, WebRequest{Action: "answer", CallID: wait(1, "ringing").ID})
			from, to := test.sender, 1-test.sender
			sender := wait(from, "active")
			original := wait(to, "active")
			req := WebRequest{Action: "transfer", Number: "103", CallID: "stale", Session: sessions[from]}
			if _, err := s.WebPhone(ctx, people[from], req); err != ErrWebConflict {
				t.Fatal("stale", err)
			}
			req.CallID = sender.ID
			if !test.optIn {
				if _, err := s.WebPhone(ctx, people[from], req); err != ErrWebConflict {
					t.Fatal("legacy", err)
				}
				wait(to, "active")
				do(from, WebRequest{Action: "hangup", CallID: sender.ID})
				return
			}
			do(from, req)
			connect(2, WebRequest{Action: "answer", CallID: wait(2, "ringing").ID})
			transferred := wait(to, "active")
			if transferred.ID != original.ID || transferred.Number != "103" || transferred.VideoPeer != people[2].ID {
				t.Fatal("incorrect peer", transferred)
			}
			wait(from, "ended")
			do(to, WebRequest{Action: "hangup", CallID: original.ID})
			wait(2, "ended")
		})
	}
}

func TestWebAudioClockTransfer(t *testing.T) {
	var clock webAudioClock
	source := netip.MustParseAddrPort("127.0.0.1:1000")
	send := func(ssrc uint32, seq uint16, ts uint32, want uint16, wantTime uint32) {
		t.Helper()
		packet := rtp.Packet{Header: rtp.Header{SSRC: ssrc, SequenceNumber: seq, Timestamp: ts}, Payload: make([]byte, 160)}
		clock.translate(source, &packet)
		if packet.SequenceNumber != want || packet.Timestamp != wantTime {
			t.Fatalf("got %d %d, want %d %d", packet.SequenceNumber, packet.Timestamp, want, wantTime)
		}
	}
	send(1, 27000, 4000, 27000, 4000)
	send(2, 42, 3900000, 27001, 4160)
	send(2, 44, 3900320, 27003, 4480)
	send(2, 43, 3900160, 27002, 4320)
	source = netip.MustParseAddrPort("127.0.0.1:2000")
	send(2, 65535, 0xffffff60, 27004, 4640)
	send(2, 0, 0, 27005, 4800)
}
