// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestCaptionRecoveryBudget(t *testing.T) {
	var c captionConnection
	at := time.Now()
	for _, tc := range []struct {
		sec   int
		audio bool
		want  int
	}{
		{0, false, 6}, {5, true, 12}, {6, true, 12}, {8, true, 6}, {72, true, 12},
	} {
		got := c.timeout(at.Add(time.Duration(tc.sec)*time.Second), tc.audio)
		if got != time.Duration(tc.want)*time.Second {
			t.Fatal(tc, got)
		}
	}
}

func TestCaptionReplayBoundaries(t *testing.T) {
	var history captionPrefix
	frame := func(ms uint32, speaker string) []byte {
		b := make([]byte, 42)
		binary.LittleEndian.PutUint32(b[2:], ms)
		b[1] = 1
		copy(b[6:], speaker)
		return b
	}
	history.accept(frame(100, "alice"), nil, "ru")
	history.accept(frame(200, "alice"), []captionResult{{Speaker: "alice", Final: true, Lines: map[string]string{"ru": "один"}}}, "ru")
	if len(history.packets) != 0 || history.gap {
		t.Fatal("replaying a final")
	}
	history.accept(frame(300, "alice"), nil, "ru")
	history.accept(frame(400, "alice"), []captionResult{{Speaker: "alice", Final: true, Lines: map[string]string{"en": "one"}}}, "ru")
	if len(history.packets) != 2 {
		t.Fatal("late translation discarded the next utterance")
	}
	history.accept(frame(500, "bob"), nil, "ru")
	if len(history.packets) != 0 || !history.gap {
		t.Fatal("replaying overlapping speakers")
	}
	silence := frame(2600, "")
	silence[1] = 0
	history.accept(silence, nil, "ru")
	if history.gap || len(history.packets) != 0 {
		t.Fatal("did not reset at silence boundary")
	}
	for i := range 81 {
		history.accept(frame(2600+uint32(i)*100, "bob"), nil, "ru")
	}
	if len(history.packets) != 0 || !history.gap {
		t.Fatal("long phrase buffer must be bounded")
	}
	history.accept(frame(10800, "bob"), []captionResult{{Speaker: "bob", Final: true, Lines: map[string]string{"ru": "два"}}}, "ru")
	if history.gap {
		t.Fatal("lost clean boundary after long utterance")
	}
}

func captionTestListener(t *testing.T) net.Listener {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("requires unix socket")
	}
	path := filepath.Join(t.TempDir(), "s")
	if len(path) > 100 {
		t.Skip("temporary path exceeds unix socket limit")
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func readCaptionPacket(conn net.Conn) ([]byte, error) {
	var header [6]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return nil, err
	}
	pcm := make([]byte, 6+int(header[1])*9636)
	copy(pcm, header[:])
	_, err := io.ReadFull(conn, pcm[6:])
	return pcm, err
}

// Drop the node mid-phrase. The room must keep its clock, replay only
// the uncommitted audio and return its sole slot on cancellation.
func TestCaptionReplayAfterEOF(t *testing.T) {
	l := captionTestListener(t)
	pool, err := newCaptionPool(Options{CaptionNodes: "unix://" + l.Addr().String(), CaptionRooms: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	h := pool.room(ctx, false, 0)
	pool.slots <- struct{}{}
	r := &captionRun{ctx: ctx, cancel: cancel, started: time.Now(), frames: make(chan captionFrame, 50)}
	r.languages.Store(1)
	h.running.Store(r)
	done := make(chan struct{})
	go func() { defer close(done); h.work(r) }()
	for i := range 20 {
		r.enqueue(captionFrame{at: r.started.Add(time.Duration(i) * 20 * time.Millisecond), tracks: []captionTrack{{id: "alice", pcm: voiceFrame{int16(i + 1)}}}})
	}
	for pass, want := range [][]int{{0, 100, 200}, {100, 200, 300}} {
		l.(*net.UnixListener).SetDeadline(time.Now().Add(5 * time.Second))
		conn, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(4 * time.Second))
		fmt.Fprintln(conn, "ready ru 1")
		for _, ms := range want {
			b, err := readCaptionPacket(conn)
			if err != nil {
				t.Fatal(err)
			}
			if len(b) != 9642 || int(binary.LittleEndian.Uint32(b[2:])) != ms || b[42] != byte(1+ms/20) {
				t.Fatal("wrong replay timestamp or samples", ms)
			}
			if pass == 0 && ms == 200 {
				break
			}
			if ms == 0 {
				fmt.Fprintln(conn, `[{"ms":0,"speaker":"alice","final":true,"lines":{"ru":"один"}}]`)
			} else {
				fmt.Fprintln(conn, "[]")
			}
		}
		if pass == 1 {
			cancel()
		}
		conn.Close()
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancellation blocked")
	}
	if len(pool.slots) != 0 || pool.cluster.nodes[0].active != 0 {
		t.Fatal("leaked caption resource")
	}
}

// Connect three actual WebRTC subscribers to a disposable speech node,
// disconnect the shared socket once and never resubscribe from the clients.
func TestCaptionReconnectWebRTC(t *testing.T) {
	l := captionTestListener(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	server, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: strings.Repeat("x", 32), Capacity: 3, CaptionNodes: "unix://" + l.Addr().String(), CaptionRooms: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	room := uuid.NewString()
	type received struct {
		peer int
		msg  captionEvent
	}
	events := make(chan received, 64)
	var clients [3]*webrtc.DataChannel
	var mic *webrtc.TrackLocalStaticRTP
	for i := range clients {
		tracks, _ := connectMeetingLayout(t, ctx, server, room, uuid.NewString(), meetingmedia.Offer{Slot: i, StageSize: 3}, nil, func(pc *webrtc.PeerConnection) {
			ch, err := pc.CreateDataChannel(captionLabel, nil)
			if err != nil {
				t.Fatal(err)
			}
			clients[i] = ch
			ch.OnMessage(func(m webrtc.DataChannelMessage) {
				var msg captionEvent
				if json.Unmarshal(m.Data, &msg) == nil {
					select {
					case events <- received{i, msg}:
					case <-ctx.Done():
					}
				}
			})
		})
		if i == 0 {
			mic = tracks[audioMedia]
		}
	}
	wait := func(state string) {
		t.Helper()
		seen := map[int]bool{}
		for len(seen) < 3 {
			select {
			case ev := <-events:
				if ev.msg.State == "error" || ev.msg.State == "denied" || ev.msg.State == "busy" {
					t.Fatal("lost listener", ev)
				}
				if ev.msg.State != state {
					continue
				}
				if state != "off" && (ev.msg.Language != "ru" || !ev.msg.Active) {
					t.Fatal("lost language", ev)
				}
				if state == "" && (!ev.msg.Final || ev.msg.Text != "проверка") {
					t.Fatal("wrong caption", ev)
				}
				seen[ev.peer] = true
			case <-ctx.Done():
				t.Fatal("missing", state, seen)
			}
		}
	}
	accept := func() net.Conn {
		t.Helper()
		l.(*net.UnixListener).SetDeadline(time.Now().Add(5 * time.Second))
		conn, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintln(conn, "ready ru 1")
		return conn
	}
	wait("off")
	for _, client := range clients {
		if err := client.SendText("ru"); err != nil {
			t.Fatal(err)
		}
	}
	first := accept()
	wait("ready")
	// The first Opus packet starts the room audio clock.
	for i := range 5 {
		if err := mic.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(i + 1), Timestamp: uint32(i+1) * 960}, Payload: []byte{0xf8, 0xff, 0xfe}}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := readCaptionPacket(first); err != nil {
		t.Fatal(err)
	}
	first.Close()
	wait("loading")
	second := accept()
	defer second.Close()
	wait("ready")
	for {
		p, err := readCaptionPacket(second)
		if err != nil {
			t.Fatal(err)
		}
		ms := binary.LittleEndian.Uint32(p[2:])
		if ms >= 500 {
			fmt.Fprintf(second, `[{"ms":%d,"speaker":"alice","final":true,"lines":{"ru":"проверка"}}]`+"\n", ms)
			break
		}
		fmt.Fprintln(second, "[]")
	}
	wait("")
	for _, ch := range clients {
		if err := ch.SendText("off"); err != nil {
			t.Fatal(err)
		}
	}
	wait("off")
	cancel()
}

// No wall-clock sleeps or live workers. Force a blocked read, then check
// that cancellation interrupts retry waits and permanently broken workers
// cannot trigger an endless restart loop.
func TestCaptionRecoveryTimeoutAndCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		pool := &captionPool{warm: make(chan *captionWorker, 4)}
		h := pool.room(ctx, false, 0)
		r := &captionRun{ctx: ctx, cancel: cancel, started: time.Now()}
		h.running.Store(r)
		c := captionConnection{run: r, room: h}
		defer c.close()
		for i := range 4 {
			local, remote := net.Pipe()
			done := make(chan struct{})
			closePipe := func() { local.Close() }
			w := &captionWorker{stdin: local, scan: bufio.NewScanner(local), cancel: closePipe, done: done}
			pool.warm <- w
			go func() {
				defer close(done)
				defer remote.Close()
				var packet [6]byte
				if _, err := io.ReadFull(remote, packet[:]); err != nil {
					return
				}
				if i == 0 {
					io.Copy(io.Discard, remote)
				} // Silent worker.
			}()
		}
		if !c.connect("") {
			t.Fatal("initial")
		}
		start := time.Now()
		if c.send(make([]byte, 6), newCaptionDelivery(), func([]byte, []byte) bool { return true }) {
			t.Fatal("unexpected success")
		}
		if c.retries != 3 || len(pool.warm) != 0 || time.Since(start) != (12+2+4+8)*time.Second {
			t.Fatal(c.retries, time.Since(start))
		}
		c.retries = 0
		go func() { time.Sleep(time.Second); cancel() }()
		start = time.Now()
		if c.connect("connection lost") || time.Since(start) != time.Second {
			t.Fatal("did not stop during retry")
		}
	})
}
