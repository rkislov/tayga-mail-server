package sipserver

import (
	"bytes"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestHDWebAudio(t *testing.T) {
	server, err := openWebRTC(config.SIPWebRTCConfig{Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer server.close()
	browser := newWebCodecPeer(t, wideCodec)
	media, answer, err := server.answer(t.Context(), netip.MustParseAddr("127.0.0.1"), browser.offer, true, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer media.close()
	offer := media.offer("0 8")
	if !bytes.Contains(offer, []byte("RTP/AVP 9 0 8")) {
		t.Fatalf("missing HD offer %s", offer)
	}
	phone := newPhone(t, &Server{}, "801", "", "")
	media.target.Store(&sipAudio{address: phone.rtp.LocalAddr().(*net.UDPAddr).AddrPort(), payload: 9})
	browser.accept(t, answer)
	until := time.Now().Add(4 * time.Second)
	for browser.pc.ConnectionState().String() != "connected" {
		if time.Now().After(until) {
			t.Fatal("ICE failed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	payload := bytes.Repeat([]byte{123, 45, 67, 89}, 40)
	pkt := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 9, SequenceNumber: 1, Timestamp: 160, SSRC: 21}, Payload: payload}
	if err = browser.track.WriteRTP(&pkt); err != nil {
		t.Fatal(err)
	}
	phone.rtp.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 2048)
	n, _, err := phone.rtp.ReadFromUDP(buf)
	var fromWeb rtp.Packet
	if err != nil || fromWeb.Unmarshal(buf[:n]) != nil || fromWeb.PayloadType != 9 || !bytes.Equal(fromWeb.Payload, payload) {
		t.Fatalf("G.722 from WebRTC: %v", err)
	}
	wire, err := pkt.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = phone.rtp.WriteToUDP(wire, advertisedAudio(t, offer)); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-browser.packets:
		if got.PayloadType != 9 || !bytes.Equal(got.Payload, payload) {
			t.Fatal("G.722 payload changed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no G.722 return audio")
	}
	for _, pt := range []uint8{0, 8} {
		var in, out phoneCodec
		for i := 0; i < 5; i++ {
			narrow := in.convert(payload, 9, pt)
			wide := out.convert(narrow, pt, 9)
			if len(narrow) != 160 || len(wide) != 160 || bytes.Equal(wide, make([]byte, 160)) {
				t.Fatalf("invalid PT%d conversion", pt)
			}
		}
	}
}

func TestHDLongRecording(t *testing.T) {
	st, tenant, _ := officePair(t)
	testLongRecording(t, st, tenant)
}

func TestHDLongRecordingPostgres(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	tenant, err := st.CreateTenant(t.Context(), "recording")
	if err != nil {
		t.Fatal(err)
	}
	testLongRecording(t, st, tenant.ID)
}
func testLongRecording(t *testing.T, st storage.Driver, tenant string) {
	s := &Server{store: st, log: slog.Default()}
	record := storage.SIPCall{ID: storage.NewID(), TenantID: tenant, CallerExtension: "101", CalleeExtension: "102"}
	c, done := s.startRecording(&record)
	// Advance wall time and RTP together, retaining real chunk writes and seeks.
	for second := 0; second <= 605; second++ {
		for len(c.queue) >= cap(c.queue)-1 {
			select {
			case <-done:
				t.Fatal("recording stopped early")
			case <-time.After(time.Millisecond):
			}
		}
		for side, pt := range []uint8{9, 8} {
			packet := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: pt, SSRC: uint32(side + 2), Timestamp: uint32(second * 8000)}, Payload: bytes.Repeat([]byte{0x43}, 160)}
			data, err := packet.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			c.receive(side, data, time.Duration(second)*time.Second)
		}
	}
	c.finish()
	<-done
	if c.overrun {
		t.Fatal("queue overrun")
	}
	ctx := t.Context()
	if _, err := st.OpenSIPMedia(ctx, storage.NewID(), "", "recording", record.ID); err == nil {
		t.Fatal("cross-tenant read")
	}
	r, err := st.OpenSIPMedia(ctx, tenant, "", "recording", record.ID)
	if err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 44)
	const size = 605*64000 + 1280
	if _, err = io.ReadFull(r, header); err != nil || string(header[:4]) != "RIFF" || binary.LittleEndian.Uint32(header[40:]) != size || binary.LittleEndian.Uint32(header[24:]) != 16000 || binary.LittleEndian.Uint16(header[22:]) != 2 {
		t.Fatalf("bad recording header %x %v", header, err)
	}
	if n, err := r.Seek(-1296, io.SeekEnd); err != nil || n != 44+size-1296 {
		t.Fatalf("seek %d %v", n, err)
	}
	end, err := io.ReadAll(r)
	if err != nil || len(end) != 1296 {
		t.Fatalf("tail length %d %v", len(end), err)
	}
	for _, side := range []int{0, 2} {
		found := false
		for i := 16 + side; i < len(end); i += 4 {
			if binary.LittleEndian.Uint16(end[i:]) != 0 {
				found = true
				break
			}
		}
		if !found {
			t.Fatal("missing audio after 600 seconds")
		}
	}
}

func TestHDVoicePrompts(t *testing.T) {
	offer := []byte("v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=Test\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio 42000 RTP/AVP 9\r\n")
	audio, err := readSIPAudio(offer)
	if err != nil || audio.payload != 9 {
		t.Fatalf("HD service: %v", err)
	}
	if formats := pickupFormats(offer); len(formats) != 1 || formats[0] != "9" {
		t.Fatal("HD pickup missing")
	}
	v := voiceSession{payload: 9}
	capture := audioCapture{limit: 3200}
	for i := 0; i < 10; i++ {
		payload := v.encodePrompt(tone(440, 20))
		if len(payload) != 160 {
			t.Fatal("wrong G.722 duration")
		}
		packet := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 9, SSRC: 11, Timestamp: uint32(i * 160)}, Payload: payload}
		wire, err := packet.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		capture.appendRTP(wire)
	}
	pcm := capture.snapshot()
	if len(pcm) != 3200 || bytes.Equal(pcm, make([]byte, 3200)) {
		t.Fatal("missing G.722 voicemail")
	}
}
