// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pion/rtp"
)

// One stream per mutually authenticated connection. No meeting IDs, signaling,
// credentials, URLs, file names or command line options cross this interface.
const workerProtocol = "tayga-video/1"
const adaptiveProtocol = "tayga-video/2"
const maxWorkerStreams = 3 * MaxHDPorts
const setupTimeout = 3 * time.Second
const idleTimeout = 10 * time.Second
const nodeCooldown = 4 * time.Second

type TranscodeTLS struct {
	CA   string `json:"ca_file"`
	Cert string `json:"cert_file"`
	Key  string `json:"key_file"`
}

func (files TranscodeTLS) config(server bool) (*tls.Config, error) {
	for _, path := range []string{files.CA, files.Cert, files.Key} {
		if !filepath.IsAbs(path) {
			return nil, errors.New("absolute transcode TLS paths required")
		}
	}
	ca, err := os.ReadFile(files.CA)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid transcode CA")
	}
	pair, err := tls.LoadX509KeyPair(files.Cert, files.Key)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13, NextProtos: []string{adaptiveProtocol, workerProtocol}}
	if server {
		cfg.ClientCAs = roots
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	} else {
		cfg.RootCAs = roots
	}
	return cfg, nil
}

// Direction is relative to the H.26x leg. "decode" converts to VP8 for
// WebRTC. "encode" produces H.264/H.265 for cameras and slides.
type TranscodeNode struct {
	PreferredOutput string `json:"preferred_output,omitempty"`
	Address         string `json:"address"`
	ServerName      string `json:"server_name"`
	Streams         int    `json:"streams"`
	Direction       string `json:"direction,omitempty"`
}
type TranscodePool struct {
	TLS           TranscodeTLS    `json:"tls"`
	Nodes         []TranscodeNode `json:"nodes"`
	DirectH26x    bool            `json:"direct_h26x,omitempty"`
	LocalFallback bool            `json:"local_fallback,omitempty"`
}

func validDirection(d string) bool { return d == "" || d == "both" || d == "encode" || d == "decode" }
func accepts(d string, toTerminal bool) bool {
	return d == "" || d == "both" || d == "encode" && toTerminal || d == "decode" && !toTerminal
}
func (p *TranscodePool) validate(local string) error {
	if p == nil {
		return nil
	}
	if len(p.Nodes) == 0 || len(p.Nodes) > 64 || p.LocalFallback && local == "" {
		return errors.New("invalid transcode pool or missing local fallback")
	}
	seen := map[string]bool{}
	for _, node := range p.Nodes {
		if _, ok := endpoint(node.Address); !ok || seen[node.Address] || node.ServerName == "" || node.Streams < 1 || node.Streams > maxWorkerStreams || !validDirection(node.Direction) {
			return errors.New("invalid video node address, identity, stream limit or direction")
		}
		if node.PreferredOutput != "" && (node.Direction == "decode" || (node.PreferredOutput != "h264" && node.PreferredOutput != "h265")) {
			return errors.New("preferred_output requires h264 or h265 on an encoding worker")
		}
		seen[node.Address] = true
	}
	return nil
}

type videoNode struct {
	performance nodePerformance
	TranscodeNode
	active                   int
	retry                    time.Time
	starts, failures, frames uint64
}
type videoPool struct {
	lastMove   time.Time
	mu         sync.Mutex
	nodes      []*videoNode
	tls        *tls.Config
	fallback   bool
	directH26x bool
}

func newVideoPool(p *TranscodePool) (*videoPool, error) {
	if p == nil {
		return nil, nil
	}
	config, err := p.TLS.config(false)
	if err != nil {
		return nil, err
	}
	pool := &videoPool{tls: config, fallback: p.LocalFallback, directH26x: p.DirectH26x}
	for _, n := range p.Nodes {
		pool.nodes = append(pool.nodes, &videoNode{TranscodeNode: n})
	}
	return pool, nil
}

// Compare utilization ratios, including pending handshakes. The node also
// enforces its own hard limit across independent gateways.
func (p *videoPool) acquire(output string, tried map[*videoNode]bool, resume bool) *videoNode {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	n := p.choose(output, tried, now, newStream)
	if n == nil && resume {
		n = p.choose(output, tried, now, resumeStream)
	}
	return n
}
func (p *videoPool) release(n *videoNode, frames uint64, failed bool) {
	p.mu.Lock()
	n.active--
	n.frames += frames
	if failed {
		n.failures++
		n.retry = time.Now().Add(nodeCooldown)
	}
	p.mu.Unlock()
}

// The job byte enumerates the only legal conversions. The worker decides
// which executable, GPU, and encoding settings it can use for this client.
type conversion struct{ input, output, profile string }

var conversions = [...]conversion{
	{avcCodec, vp8Codec, ""}, {hevcCodec, vp8Codec, ""},
	{vp8Codec, avcCodec, "baseline"}, {vp8Codec, avcCodec, "high"}, {vp8Codec, hevcCodec, ""},
	// Keep the first five wire IDs stable. These two conversions terminate
	// at a terminal, so only encode/both workers may accept them.
	{avcCodec, hevcCodec, ""}, {hevcCodec, avcCodec, "baseline"},
}
var errWorkerBusy = errors.New("no available video worker")
var errWire = errors.New("invalid video worker protocol")

func (p *videoPool) connect(ctx context.Context, n *videoNode, v *videoEncoder) (net.Conn, error) {
	config := p.tls.Clone()
	config.ServerName = n.ServerName
	dialer := tls.Dialer{Config: config}
	setup, cancel := context.WithTimeout(ctx, setupTimeout)
	defer cancel()
	var hello [4]byte
	hello[0], hello[1] = 'T', 1
	if v.hd {
		hello[3] = 1
	}
	found := false
	for i, j := range conversions {
		if j == (conversion{v.input, v.output, v.profile}) {
			hello[2] = byte(i)
			found = true
			break
		}
	}
	if !found {
		return nil, errWire
	}
	conn, err := dialer.DialContext(setup, "tcp4", n.Address)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	protocol := conn.(*tls.Conn).ConnectionState().NegotiatedProtocol
	if protocol != workerProtocol && protocol != adaptiveProtocol {
		return nil, errWire
	}
	deadline, _ := setup.Deadline()
	_ = conn.SetDeadline(deadline)
	if _, err = conn.Write(hello[:]); err != nil {
		return nil, err
	}
	var status [1]byte
	if _, err = io.ReadFull(conn, status[:]); err != nil {
		return nil, err
	}
	if status[0] != 1 {
		return nil, errWorkerBusy
	}
	_ = conn.SetDeadline(time.Time{})
	v.quality.capable.Store(v.hd && protocol == adaptiveProtocol)
	ok = true
	return conn, nil
}

// Keep the writer independent from the reader. A slow or unreachable worker
// cannot block the SIP, audio, or SFU goroutines that enqueue complete frames.
func (v *videoEncoder) sendUnits(ctx context.Context, c net.Conn, first accessUnit, pending chan<- pendingFrame) error {
	// Only send keepalives while the source is idle. A worker receiving
	// continuous video but producing no RTP must hit the read deadline.
	heartbeat := time.NewTimer(idleTimeout / 3)
	defer heartbeat.Stop()
	u := first
	var header [8]byte
	params := v.parameterSets
	var level videoLevel
	for {
		length := len(u.payload) + len(params)
		if length > maxVideoBytes {
			return errWire
		}
		if pending != nil && length > 0 {
			if v.isKey(u) {
				level = v.keyBudget(time.Now())
			}
			select {
			case pending <- pendingFrame{stamp: u.timestamp, sent: time.Now(), level: level}:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		word := uint32(length)
		if length != 0 {
			word |= uint32(level) << 30
		}
		binary.BigEndian.PutUint32(header[:4], word)
		binary.BigEndian.PutUint32(header[4:], u.timestamp)
		_ = c.SetWriteDeadline(time.Now().Add(setupTimeout))
		for _, data := range [][]byte{header[:], params, u.payload} {
			if len(data) != 0 {
				if _, err := c.Write(data); err != nil {
					return err
				}
			}
		}
		params = nil
		heartbeat.Reset(idleTimeout / 3)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case u = <-v.queue:
		case <-heartbeat.C:
			u = accessUnit{}
		}
	}
}

func (v *videoEncoder) remote(parent context.Context, c net.Conn, first accessUnit, feedback *streamFeedback, deliver func(*rtp.Packet) error) error {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	// Bound the entire HD pipeline, including the TLS socket buffers. A
	// small P-frame can otherwise sit behind several seconds of video.
	// The SD output rate can be lower than the input rate and cannot use
	// one acknowledgement per input frame.
	var pending chan pendingFrame
	if v.hd {
		pending = make(chan pendingFrame, 16)
	}
	go func() { defer close(done); _ = v.sendUnits(ctx, c, first, pending); c.Close() }()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer func() { stop(); cancel(); c.Close(); <-done }()
	var header [2]byte
	var raw [1536]byte
	for {
		_ = c.SetReadDeadline(time.Now().Add(idleTimeout))
		if _, e := io.ReadFull(c, header[:]); e != nil {
			return e
		}
		n := int(binary.BigEndian.Uint16(header[:]))
		if n == 0 {
			continue
		}
		if n < 13 || n > len(raw) {
			return errWire
		}
		if _, e := io.ReadFull(c, raw[:n]); e != nil {
			return e
		}
		var packet rtp.Packet
		if packet.Unmarshal(raw[:n]) != nil || packet.Version != 2 || packet.PayloadType != 96 || len(packet.Payload) == 0 || len(packet.Payload) > 1400 {
			return errWire
		}
		var acked pendingFrame
		if pending != nil && packet.Marker {
			var err error
			acked, err = v.acknowledge(pending, &packet)
			if err != nil {
				return err
			}
		}
		if err := deliver(&packet); err != nil {
			return err
		}
		if pending != nil && packet.Marker {
			if v.priority != nil {
				v.priority.budget.frames[acked.level].Add(1)
			}
			feedback.ack(acked, len(pending), time.Now(), v.output)
			if feedback.target != nil {
				return errRebalance
			}
		}
	}
}

func (v *videoEncoder) distributed(ctx context.Context, first accessUnit, deliver func(*rtp.Packet) error, resume bool) error {
	pool := v.pool
	tried := map[*videoNode]bool{}
	var seq uint16
	var ssrc uint32
	var started bool
	var retryOnce bool
	var deliveryErr error
	var frames uint64
	relay := func(packet *rtp.Packet) error {
		if !started {
			seq, ssrc = packet.SequenceNumber, packet.SSRC
			started = true
		}
		packet.SequenceNumber, packet.SSRC = seq, ssrc
		seq++
		if packet.Marker {
			frames++
		}
		deliveryErr = deliver(packet)
		return deliveryErr
	}
	var reserved *videoNode
	defer func() {
		if reserved != nil {
			pool.release(reserved, 0, false)
		}
	}()
	for ctx.Err() == nil {
		node := reserved
		reserved = nil
		if node == nil {
			node = pool.acquire(v.output, tried, resume || started)
		}
		if node == nil {
			if pool.fallback {
				log.Printf("video pool exhausted, using local FFmpeg for %s to %s", v.input, v.output)
				return v.local(ctx, first, relay)
			}
			// With no spare capacity give an interrupted worker one
			// cooldown to recover. Do not delay initial admission failures.
			if started && !retryOnce {
				retryOnce = true
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(nodeCooldown):
				}
				clear(tried)
				wait, stop := context.WithTimeout(ctx, idleTimeout)
				var err error
				first, err = v.nextKey(wait)
				stop()
				if err != nil {
					return err
				}
				continue
			}
			return errWorkerBusy
		}
		tried[node] = true
		conn, err := pool.connect(ctx, node, v)
		if err != nil {
			pool.release(node, 0, ctx.Err() == nil)
			if ctx.Err() == nil {
				log.Printf("video worker %s rejected stream: %v", node.Address, err)
			}
			continue
		}
		frames = 0
		fb := streamFeedback{pool: pool, node: node, encoder: v}
		err = v.remote(ctx, conn, first, &fb, relay)
		reserved = fb.target
		pool.release(node, frames, ctx.Err() == nil && deliveryErr == nil && reserved == nil)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if deliveryErr != nil {
			return deliveryErr
		}
		if reserved != nil {
			clear(tried)
			retryOnce = false
			log.Printf("video worker %s congested, switching to %s at keyframe", node.Address, reserved.Address)
		} else {
			log.Printf("video worker %s interrupted after %d frames: %v", node.Address, frames, err)
		}
		if frames >= 30 && reserved == nil {
			retryOnce = false
			// A previous outage may have ended while the new node was in use.
			clear(tried)
			tried[node] = true
		}
		// Never replay a GOP after a broken stream. Resume from a fresh keyframe.
		wait, stop := context.WithTimeout(ctx, idleTimeout)
		first, err = v.nextKey(wait)
		stop()
		if err != nil {
			return fmt.Errorf("waiting for video restart: %w", err)
		}
	}
	return ctx.Err()
}

// An HD encoder can finish cleanly at an IDR boundary with one input
// picture still buffered. Accept exactly the next *submitted* timestamp
// only on a level change, ending in an independently decodable picture.
// Preserve the missing timestamp as a gap. Never credit it as a delivery.
func (v *videoEncoder) acknowledge(pending <-chan pendingFrame, packet *rtp.Packet) (pendingFrame, error) {
	var head pendingFrame
	select {
	case head = <-pending:
	default:
		return pendingFrame{}, errWire
	}
	if packet.Timestamp == head.stamp {
		return head, nil
	}
	if !v.quality.capable.Load() || !packet.Marker || !terminalKeyEnd(v.output, packet.Payload) {
		return pendingFrame{}, errWire
	}
	select {
	case next := <-pending:
		if next.level != head.level && next.stamp == packet.Timestamp {
			if v.priority != nil {
				v.priority.budget.missingTail.Add(1)
			}
			return next, nil
		}
	default:
	}
	return pendingFrame{}, errWire
}

func terminalKeyEnd(codec string, b []byte) bool {
	if len(b) < 2 || b[0]&128 != 0 {
		return false
	}
	switch codec {
	case avcCodec:
		return b[0]&31 == 5 || b[0]&31 == 28 && len(b) > 2 && b[1] == 0x45
	case hevcCodec:
		kind := b[0] >> 1 & 63
		if kind == 49 {
			if len(b) < 4 || b[2]&0xc0 != 0x40 {
				return false
			}
			kind = b[2] & 63
		}
		return len(b) >= 3 && (kind == 19 || kind == 20)
	}
	return false
}
