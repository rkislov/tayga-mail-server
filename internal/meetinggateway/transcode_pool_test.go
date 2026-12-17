// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp"
)

func TestTranscodeScheduling(t *testing.T) {
	enc := &videoNode{TranscodeNode: TranscodeNode{Streams: 50, Direction: "encode"}}
	a := &videoNode{TranscodeNode: TranscodeNode{Streams: 10, Direction: "decode"}}
	b := &videoNode{TranscodeNode: TranscodeNode{Streams: 40, Direction: "decode"}}
	pool := &videoPool{nodes: []*videoNode{enc, a, b}}
	for range 25 {
		if pool.acquire(vp8Codec, nil, false) == nil {
			t.Fatal("missing decode capacity")
		}
		if pool.acquire(avcCodec, nil, false) != enc {
			t.Fatal("wrong direction")
		}
	}
	if a.active != 5 || b.active != 20 {
		t.Fatalf("unbalanced %d:%d", a.active, b.active)
	}
	for range 25 {
		pool.acquire(vp8Codec, nil, false)
		pool.acquire(avcCodec, nil, false)
	}
	if pool.acquire(avcCodec, nil, false) != nil || pool.acquire(vp8Codec, nil, false) != nil {
		t.Fatal("exceeded capacity")
	}
	pool.release(a, 19, true)
	if pool.acquire(vp8Codec, nil, false) != nil || a.failures != 1 || a.frames != 19 {
		t.Fatal("missing cooldown")
	}
	a.retry = time.Time{}
	if pool.acquire(vp8Codec, map[*videoNode]bool{a: true}, false) != nil || pool.acquire(vp8Codec, nil, false) != a {
		t.Fatal("retry logic")
	}
}

func TestTranscodeCodecPreference(t *testing.T) {
	a := &videoNode{TranscodeNode: TranscodeNode{Streams: 2, Direction: "encode", PreferredOutput: "h264"}}
	h := &videoNode{TranscodeNode: TranscodeNode{Streams: 1, Direction: "encode", PreferredOutput: "h265"}}
	p := &videoPool{nodes: []*videoNode{a, h}}
	if p.acquire(hevcCodec, nil, false) != h || p.acquire(hevcCodec, nil, false) != a || p.acquire(avcCodec, nil, false) != a || p.acquire(hevcCodec, nil, false) != nil {
		t.Fatal("preference/overflow")
	}
	p.release(h, 1, false)
	if p.acquire(vp8Codec, nil, false) != nil || p.acquire(avcCodec, nil, false) != h {
		t.Fatal("wrong fallback")
	}
}

func TestTranscodeConfig(t *testing.T) {
	n := TranscodeNode{Address: "10.0.0.1:8000", Streams: 10, Direction: "decode", ServerName: "media.test"}
	p := &TranscodePool{Nodes: []TranscodeNode{n}}
	check(t, p.validate(""))
	for _, change := range []func(*TranscodeNode){
		func(n *TranscodeNode) { n.Address = "0.0.0.0:8000" },
		func(n *TranscodeNode) { n.Direction = "bad" },
		func(n *TranscodeNode) { n.PreferredOutput = "h265" },
		func(n *TranscodeNode) { n.Direction = "both"; n.PreferredOutput = "bad" },
		func(n *TranscodeNode) { n.Streams = 0 },
		func(n *TranscodeNode) { n.Streams = maxWorkerStreams + 1 },
		func(n *TranscodeNode) { n.ServerName = "" },
	} {
		p.Nodes[0] = n
		change(&p.Nodes[0])
		if p.validate("") == nil {
			t.Fatal("invalid node accepted")
		}
	}
	p.Nodes = []TranscodeNode{n, n}
	if p.validate("") == nil {
		t.Fatal("duplicate node")
	}
	p.Nodes = p.Nodes[:1]
	p.LocalFallback = true
	if p.validate("") == nil {
		t.Fatal("fallback without FFmpeg")
	}
	exe, err := os.Executable()
	check(t, err)
	cfg := WorkerConfig{Listen: n.Address, Streams: 10, GatewayName: "gateway.test", FFmpeg: exe, Accelerator: "cpu"}
	check(t, cfg.validate())
	cfg.HWDecode = true
	if cfg.validate() == nil {
		t.Fatal("CPU cannot satisfy hardware_decode")
	}
	cfg.Accelerator = "other"
	if cfg.validate() == nil {
		t.Fatal("unknown accelerator accepted")
	}
	for _, acc := range []string{"videotoolbox", "nvenc"} {
		cfg.Accelerator = acc
		check(t, cfg.validate())
		v := newVideoEncoder(exe, vp8Codec, avcCodec, "baseline", nil)
		v.accelerator = acc
		v.hd = true
		flags := strings.Join(v.args(1234, 10), " ")
		if !strings.Contains(flags, "h264_"+acc) || strings.Contains(flags, "libx264") ||
			acc == "videotoolbox" && !strings.Contains(flags, "-allow_sw 0") || acc == "nvenc" && !strings.Contains(flags, "-zerolatency 1") {
			t.Fatal(flags)
		}
	}
}

// Use distinct leaf certificates with clientAuth/serverAuth EKUs.
func workerIdentities(t *testing.T) (TranscodeTLS, TranscodeTLS) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, typ string, data []byte) string {
		path := filepath.Join(dir, name)
		check(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: data}), 0600))
		return path
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	check(t, err)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	raw, err := x509.CreateCertificate(rand.Reader, ca, ca, pub, key)
	check(t, err)
	path := write("ca.pem", "CERTIFICATE", raw)
	leaf := func(name string, usage x509.ExtKeyUsage, serial int64) TranscodeTLS {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		check(t, err)
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), DNSNames: []string{name}, ExtKeyUsage: []x509.ExtKeyUsage{usage},
			KeyUsage: x509.KeyUsageDigitalSignature, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter}
		raw, err := x509.CreateCertificate(rand.Reader, cert, ca, pub, key)
		check(t, err)
		pk, err := x509.MarshalPKCS8PrivateKey(priv)
		check(t, err)
		return TranscodeTLS{CA: path, Cert: write(name+".pem", "CERTIFICATE", raw), Key: write(name+".key", "PRIVATE KEY", pk)}
	}
	return leaf("gateway.test", x509.ExtKeyUsageClientAuth, 2), leaf("video.test", x509.ExtKeyUsageServerAuth, 3)
}

func startTestWorker(t *testing.T, cfg WorkerConfig) (TranscodeNode, context.CancelFunc) {
	t.Helper()
	server, err := cfg.TLS.config(true)
	check(t, err)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	check(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- cfg.serve(ctx, ln, server) }()
	t.Cleanup(func() { cancel(); check(t, <-stopped) })
	return TranscodeNode{Address: ln.Addr().String(), Streams: cfg.Streams, ServerName: "video.test", Direction: cfg.Direction}, cancel
}

func TestTranscodeAuthenticationAndLimit(t *testing.T) {
	client, server := workerIdentities(t)
	cfg := WorkerConfig{TLS: server, Streams: 1, Direction: "decode", GatewayName: "gateway.test"}
	n, _ := startTestWorker(t, cfg)
	p, err := newVideoPool(&TranscodePool{TLS: client, Nodes: []TranscodeNode{n}})
	check(t, err)
	v := newVideoEncoder("", avcCodec, vp8Codec, "", nil)
	dial := func(node TranscodeNode, enc *videoEncoder) error {
		c, e := p.connect(t.Context(), &videoNode{TranscodeNode: node}, enc)
		if c != nil {
			c.Close()
		}
		return e
	}
	wrong := n
	wrong.ServerName = "wrong.test"
	if dial(wrong, v) == nil {
		t.Fatal("accepted wrong server identity")
	}
	cfg.GatewayName = "wrong.test"
	other, _ := startTestWorker(t, cfg)
	if dial(other, v) == nil {
		t.Fatal("accepted wrong gateway identity")
	}
	if !errors.Is(dial(n, newVideoEncoder("", vp8Codec, hevcCodec, "", nil)), errWorkerBusy) {
		t.Fatal("wrong worker direction accepted")
	}
	if !errors.Is(dial(n, newVideoEncoder("", avcCodec, avcCodec, "", nil)), errWire) {
		t.Fatal("unknown conversion accepted")
	}
	active, err := p.connect(t.Context(), p.nodes[0], v)
	check(t, err)
	defer active.Close()
	if !errors.Is(dial(n, v), errWorkerBusy) {
		t.Fatal("overbooked worker")
	}
	_, err = active.Write([]byte{255, 255, 255, 255, 0, 0, 0, 0})
	check(t, err)
	check(t, active.SetReadDeadline(time.Now().Add(time.Second)))
	if _, err = active.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("oversize frame was not rejected: %v", err)
	}
}

func TestTranscodeLiveFailover(t *testing.T) {
	exe := os.Getenv("TAYGA_TEST_FFMPEG")
	if exe == "" {
		t.Skip("requires FFmpeg")
	}
	client, server := workerIdentities(t)
	cfg := WorkerConfig{TLS: server, Streams: 1, Direction: "encode", GatewayName: "gateway.test", FFmpeg: exe}
	n1, fail := startTestWorker(t, cfg)
	n2, _ := startTestWorker(t, cfg)
	p, err := newVideoPool(&TranscodePool{TLS: client, Nodes: []TranscodeNode{n1, n2}})
	check(t, err)
	v := newVideoEncoder("", vp8Codec, avcCodec, "baseline", nil)
	v.pool = p
	v.hd = true
	key := videoFrame(t, exe, vp8Codec, "red")[44:]
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() {
		tick := time.NewTicker(time.Second / 30)
		defer tick.Stop()
		for ts := uint32(3000); ; ts += 3000 {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			select {
			case <-ctx.Done():
				return
			case v.queue <- accessUnit{timestamp: ts, payload: key}:
			}
		}
	}()
	var ssrc, last uint32
	var seq uint16
	var started bool
	done := errors.New("test complete")
	err = v.run(ctx, func(pkt *rtp.Packet) error {
		if started && (ssrc != pkt.SSRC || seq+1 != pkt.SequenceNumber) {
			return errors.New("RTP discontinuity")
		}
		started = true
		ssrc, seq = pkt.SSRC, pkt.SequenceNumber
		if pkt.Marker {
			if pkt.Timestamp <= last {
				return errors.New("stale frame")
			}
			last = pkt.Timestamp
			if p.nodes[1].starts > 0 {
				return done
			}
			if last >= 9000 {
				fail()
			}
		}
		return nil
	})
	if !errors.Is(err, done) || p.nodes[0].failures != 1 || p.nodes[1].starts != 1 || p.nodes[0].active+p.nodes[1].active != 0 {
		t.Fatalf("failed to restore encoded stream: %v", err)
	}
}

func TestTranscodeHardware(t *testing.T) {
	backend, exe := os.Getenv("TAYGA_TEST_ACCELERATOR"), os.Getenv("TAYGA_TEST_FFMPEG")
	if backend == "" || exe == "" {
		t.Skip("requires accelerator and FFmpeg")
	}
	client, server := workerIdentities(t)
	cfg := WorkerConfig{Listen: "127.0.0.1:10001", TLS: server, Streams: 2, GatewayName: "gateway.test", FFmpeg: exe, Accelerator: backend, HWDecode: true, HardwareScale169: backend == "videotoolbox" && os.Getenv("TAYGA_TEST_SCALE_VT") == "1"}
	check(t, cfg.validate())
	check(t, cfg.probe(t.Context()))
	node, _ := startTestWorker(t, cfg)
	pool, err := newVideoPool(&TranscodePool{TLS: client, Nodes: []TranscodeNode{node}})
	check(t, err)
	for _, job := range conversions {
		t.Run(job.input+"-"+job.output+"-"+job.profile, func(t *testing.T) {
			key := videoFrame(t, exe, job.input, "blue")
			if job.input == vp8Codec {
				key = key[44:]
			}
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			v := newVideoEncoder("", job.input, job.output, job.profile, nil)
			v.hd, v.pool = true, pool
			go func() {
				for i := uint32(1); ; i++ {
					select {
					case <-ctx.Done():
						return
					case v.queue <- accessUnit{timestamp: i * 3000, payload: key}:
					}
				}
			}()
			done := errors.New("received pictures")
			recv := newVideoEncoder("", job.output, "", "", nil)
			count := 0
			err := v.run(ctx, func(packet *rtp.Packet) error {
				recv.push(packet)
				if packet.Marker {
					select {
					case u := <-recv.queue:
						count++
						if len(u.payload) == 0 || u.timestamp != uint32(count)*3000 {
							return errWire
						}
						if count == 30 {
							return done
						}
					default:
						return errWire
					}
				}
				return nil
			})
			if !errors.Is(err, done) {
				t.Fatalf("hardware %s, %d frames: %v", backend, count, err)
			}
		})
	}
}

func TestTranscodePressureResumesOnKey(t *testing.T) {
	v := newVideoEncoder("", avcCodec, vp8Codec, "", nil)
	push := func(ts uint32, nal byte) {
		v.push(&rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, Timestamp: ts, SequenceNumber: uint16(ts)}, Payload: []byte{nal, 1, 2}})
	}
	for i := 1; i <= cap(v.queue); i++ {
		push(uint32(i), 0x65)
	}
	push(10, 0x41)
	if !v.waitForKey {
		t.Fatal("broken prediction chain not detected")
	}
	<-v.queue
	push(11, 0x41)
	if len(v.queue) != cap(v.queue)-1 {
		t.Fatal("orphaned inter picture")
	}
	// A slot freed during recovery must not let stale frames survive.
	push(12, 0x65)
	push(13, 0x41)
	if len(v.queue) != 2 || (<-v.queue).timestamp != 12 || (<-v.queue).timestamp != 13 || v.waitForKey {
		t.Fatal("keyframe did not displace a partially drained backlog")
	}
	for i := 1; i <= cap(v.queue); i++ {
		push(20+uint32(i), 0x41)
	}
	push(40, 0x65)
	if len(v.queue) != 1 || (<-v.queue).timestamp != 40 || v.waitForKey {
		t.Fatal("keyframe did not displace a full backlog")
	}
	v.input = hevcCodec
	if !v.isKey(accessUnit{payload: []byte{0, 0, 1, 19 << 1, 1}}) || v.isKey(accessUnit{payload: []byte{0, 0, 0, 1, 1 << 1, 1}}) {
		t.Fatal("wrong HEVC key detection")
	}
}
