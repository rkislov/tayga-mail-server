// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
)

func TestSpeechSDP(t *testing.T) {
	s := Server{listen: netip.MustParseAddrPort("127.0.0.1:5068"), peer: netip.MustParseAddrPort("127.0.0.1:5070")}
	const line = "m=audio 23000 RTP/AVP "
	offer := func(desc string) (*trunkMedia, error) {
		return s.negotiateSDP([]byte(sipOffer+line+desc+"\r\n"), false)
	}
	m, e := offer("9 0")
	check(t, e)
	m.close()
	if m.audio.payload != 0 {
		t.Fatal("unavailable codec selected")
	}
	s.speech = &speechEngine{siren: true}
	for _, desc := range []string{"9\r\na=rtpmap:9 G722/16000", "4\r\na=fmtp:4 bitrate=5300", "110\r\na=rtpmap:110 G7221/16000", "110\r\na=rtpmap:110 G7221/16000\r\na=fmtp:110 bitrate=48000", "110\r\na=rtpmap:110 VP8/90000", "18\r\na=rtpmap:18 PCMA/8000"} {
		if m, e := offer(desc); e == nil {
			m.close()
			t.Errorf("accepted %q", desc)
		}
	}
	for _, desc := range []string{"9", "4", "18", "110\r\na=rtpmap:110 G7221/16000\r\na=fmtp:110 bitrate=24000", "114\r\na=rtpmap:114 G7221/32000\r\na=fmtp:114 bitrate=48000"} {
		m, e := offer(desc)
		check(t, e)
		m.close()
		if m.audio.speech == nil || !s.speech.offered(m.audio) {
			t.Errorf("bad answer %s", m.answer)
		}
	}
	s.speech.siren = false
	m, e = offer("111 8\r\na=rtpmap:111 G7221/16000\r\na=fmtp:111 bitrate=32000")
	check(t, e)
	m.close()
	if m.audio.payload != 8 {
		t.Fatal("unavailable G7221 accepted")
	}
	m, _, e = s.lobbyMedia([]byte(sipOffer + line + "9 0 101\r\na=rtpmap:101 telephone-event/8000\r\n"))
	check(t, e)
	m.close()
	if m.audio.payload != 0 {
		t.Fatal("IVR codec mismatch")
	}
	var sizes [12]int
	f := speechFormat{name: "G723", bytes: 24, ms: 30}
	mixed := make([]byte, 44)
	mixed[24] = 1
	if f.frames(mixed, &sizes) != 2 || sizes[1] != 20 || f.frames(mixed[:43], &sizes) != 0 || f.frames([]byte{3}, &sizes) != 0 {
		t.Fatal("G723 framing")
	}
}

func tone48(data []byte, hz float64) float64 {
	var x, y float64
	for i := range len(data) / 2 {
		s, c := math.Sincos(2 * math.Pi * hz * float64(i) / 48000)
		sample := float64(int16(binary.LittleEndian.Uint16(data[i*2:])))
		x += s * sample
		y += c * sample
	}
	return math.Hypot(x, y) * 4 / float64(len(data))
}

// Two real SIP callers exchange different tones through the SFU. Every
// codec must decode into Opus and re-encode Opus in the reverse direction.
func TestSpeechBridge(t *testing.T) {
	helper := os.Getenv("TAYGA_TEST_AUDIO")
	if helper == "" {
		t.Skip("requires native codec helper")
	}
	engine, err := openSpeechEngine(helper)
	check(t, err)
	for _, pt := range []uint8{9, 4, 18, 110, 111, 112, 113, 114} {
		if pt >= 110 && !engine.siren {
			continue
		}
		t.Run(fmt.Sprint(pt), func(t *testing.T) {
			f := makeVideoRooms(t, 6, false, "", 1, func(_ *httptest.Server, c *Config) { c.AudioHelper = helper })[0]
			phoneFor := func(ext string, pt uint8) *phone {
				return &phone{sip: f.peer, audio: loopback(t), target: f.gw.LocalAddr(), extension: ext, id: uuid.NewString(), pt: pt}
			}
			a, b := phoneFor("7001", pt), phoneFor("7002", 0)
			_, attrs := engine.offer()
			desc := fmt.Sprintf("%sm=audio %d RTP/AVP %d\r\n%s", sipOffer, a.audio.LocalAddr().(*net.UDPAddr).Port, pt, attrs)
			res := a.requestSDP(t, "INVITE", 200, desc)
			a.to = res.To().Value()
			var ans sdp.SessionDescription
			check(t, ans.Unmarshal(res.Body()))
			audio := ans.MediaDescriptions[0]
			a.audioDest = &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: audio.MediaName.Port.Value}
			a.request(t, "ACK", 0)
			b.connect(t)
			stream, _ := selectCodec(audio, false, engine)
			if stream == nil || stream.speech == nil || stream.payload != pt {
				t.Fatal("wrong codec")
			}
			format := stream.speech
			duration := max(format.ms, 20)
			if !strings.Contains(string(res.Body()), fmt.Sprint("a=ptime:", duration)) {
				t.Fatal("ptime")
			}
			enc, e := format.start(t.Context(), "encode")
			check(t, e)
			defer enc.close()
			dec, e := format.start(t.Context(), "decode")
			check(t, e)
			defer dec.close()
			pcm := make([]byte, format.ms*96)
			for i := range len(pcm) / 2 {
				binary.LittleEndian.PutUint16(pcm[2*i:], uint16(int16(12000*math.Sin(float64(i)*2*math.Pi*700/48000))))
			}
			wire := make([]byte, format.bytes*(duration/format.ms))
			step := uint32(duration * format.clock / 1000)
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for i := 0; i < 1800; i += 10 {
				<-tick.C
				if i%duration == 0 {
					for j := 0; j < len(wire); j += format.bytes {
						check(t, enc.frame(pcm, wire[j:j+format.bytes]))
					}
					sendPacket(t, a.audio, a.audioDest, uint16(i/duration), pt, uint32(i/duration)*step, wire)
				}
				if i%20 == 0 {
					sendPacket(t, b.audio, b.audioDest, uint16(i/20), 0, uint32(i*8), tone(0, 1100))
				}
			}
			var hits [2]int
			for index, p := range []*phone{a, b} {
				check(t, p.audio.SetReadDeadline(time.Now().Add(60*time.Millisecond)))
				var previous uint32
				for {
					var raw [2048]byte
					n, _, e := p.audio.ReadFromUDP(raw[:])
					if os.IsTimeout(e) {
						break
					}
					check(t, e)
					var pkt rtp.Packet
					check(t, pkt.Unmarshal(raw[:n]))
					if pkt.PayloadType != p.pt {
						t.Fatal("unexpected payload type")
					}
					if index == 1 {
						if level(0, 700, pkt.Payload) > 800 && level(0, 1100, pkt.Payload) < 500 {
							hits[index]++
						}
						continue
					}
					if previous != 0 && (pkt.Timestamp-previous)%step != 0 {
						t.Fatal("wrong RTP clock")
					}
					previous = pkt.Timestamp
					if len(pkt.Payload) != len(wire) {
						t.Fatal("invalid packet length")
					}
					for j := 0; j < len(wire); j += format.bytes {
						check(t, dec.frame(pkt.Payload[j:j+format.bytes], pcm))
						if tone48(pcm, 1100) > 900 && tone48(pcm, 700) < 650 {
							hits[index]++
						}
					}
				}
			}
			t.Logf("%s rate=%d bitrate=%d clock=%d verified=%v", format.name, format.rate, format.bitrate, format.clock, hits)
			if min(hits[0], hits[1]) < 10 {
				t.Error("missing two-way speech")
			}
			a.request(t, "BYE", 200)
			b.request(t, "BYE", 200)
		})
	}
}
