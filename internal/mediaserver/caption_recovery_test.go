// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bufio"
	"bytes"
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

func replayTick(ms uint32, ids ...string) []byte {
	pcm := make([]byte, 6+len(ids)*captionTrackStride)
	pcm[0], pcm[1] = 1, byte(len(ids))
	binary.LittleEndian.PutUint32(pcm[2:], ms)
	for i, id := range ids {
		block := pcm[6+i*captionTrackStride:]
		copy(block, id)
		block[36] = id[0]
	}
	return pcm
}

func TestCaptionReplayBoundaries(t *testing.T) {
	var history captionPrefix
	final := []captionResult{{Speaker: "alice", Final: true, Lines: map[string]string{"ru": "один"}}}
	history.accept(replayTick(100, "alice"), nil, "ru")
	history.accept(replayTick(200, "alice"), final, "ru")
	if packets, gap := history.replay(); gap || len(packets) != 0 {
		t.Fatal("replaying a final")
	}
	history.accept(replayTick(300, "alice"), nil, "ru")
	history.accept(replayTick(400, "alice"), []captionResult{{Speaker: "alice", Final: true, Lines: map[string]string{"en": "one"}}}, "ru")
	if len(history.packets) != 2 {
		t.Fatal("late translation discarded the next utterance")
	}
	history.accept(replayTick(500, "bob"), nil, "ru")
	for i := range 20 {
		history.accept(replayTick(600+uint32(i)*100), nil, "ru")
	}
	if packets, gap := history.replay(); gap || len(packets) != 0 {
		t.Fatal("did not reset at silence boundary")
	}
	for i := range replayTicks {
		history.accept(replayTick(2600+uint32(i)*100, "alice"), nil, "ru")
	}
	history.accept(replayTick(10600, "alice", "bob"), nil, "ru")
	history.accept(replayTick(10700, "alice", "charlie", "bob"), nil, "ru")
	packets, gap := history.replay()
	if !gap || len(packets) != 2 || !bytes.Equal(packets[0], replayTick(10600, "bob")) ||
		!bytes.Equal(packets[1], replayTick(10700, "charlie", "bob")) {
		t.Fatal("clipped phrase must not mask other microphones")
	}
	history.accept(replayTick(10800, "alice"), []captionResult{{GapMS: 100}}, "ru")
	if packets, gap := history.replay(); gap || len(packets) != 0 {
		t.Fatal("replayed across a gap")
	}
}

func TestCaptionReplayMemoryBudget(t *testing.T) {
	var history captionPrefix
	var ids [40]string
	for i := range ids {
		ids[i] = fmt.Sprintf("speaker-%02d", i)
	}
	for i := range 17 {
		history.accept(replayTick(uint32(i)*100, ids[:]...), nil, "ru")
		if history.blocks > replayBlocks {
			t.Fatal("too much retained audio")
		}
	}
	if packets, gap := history.replay(); !gap || len(packets) != 0 {
		t.Fatal("partial phrases after exceeding the room budget")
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
	// All microphones send every 20 ms, even in silence. A finishes her
	// first turn and starts a second while B continues and C interrupts.
	stages := []*peer{{id: "a"}, {id: "b"}, {id: "c"}}
	sample := func(id byte, frame int) int16 { return 1000*int16('d'-id) + int16(frame) }
	live := []string{"ab", "b", "bc", "abc", "abc", "ac"}
	for tick, speaking := range live {
		for i := range 5 {
			frame := tick*5 + i
			for _, p := range stages {
				value := int16(2)
				if strings.Contains(speaking, p.id) {
					value = sample(p.id[0], frame)
				}
				p.voice.queue = make([]int16, voiceSamples)
				for j := range p.voice.queue {
					p.voice.queue[j] = value
				}
				p.voice.take()
			}
			h.capture(r.started.Add(time.Duration(frame)*20*time.Millisecond), stages)
		}
	}
	for pass, want := range [][]string{live[:5], {"b", "b", "bc", "abc", "abc", "ac"}} {
		l.(*net.UnixListener).SetDeadline(time.Now().Add(5 * time.Second))
		conn, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(4 * time.Second))
		fmt.Fprintln(conn, "ready ru 1")
		for tick, ids := range want {
			b, err := readCaptionPacket(conn)
			if err != nil {
				t.Fatal(err)
			}
			if int(b[1]) != len(ids) || int(binary.LittleEndian.Uint32(b[2:])) != tick*100 {
				t.Fatal("wrong replay timestamp or track count", pass, tick)
			}
			for j := range ids {
				block := b[6+j*captionTrackStride:]
				if block[0] != ids[j] {
					t.Fatal("wrong speaker", pass, tick, j)
				}
				for i := range 5 {
					if got := int16(binary.LittleEndian.Uint16(block[36+i*voiceSamples*2:])); got != sample(ids[j], tick*5+i) {
						t.Fatal("mixed or shifted audio", pass, tick, j, i)
					}
				}
			}
			if pass == 0 && tick == 4 {
				break
			}
			if pass == 0 && tick == 1 {
				fmt.Fprintln(conn, `[{"ms":0,"speaker":"a","final":true,"lines":{"ru":"один"}}]`)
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
