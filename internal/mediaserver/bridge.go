// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

const (
	bridgeOriginHeader = "X-Tayga-SFU-Origin"
	bridgeTargetHeader = "X-Tayga-SFU-Target"
	bridgeSizeHeader   = "X-Tayga-SFU-Stage-Size"
	bridgeType         = "application/vnd.tayga.meeting-rtp.v1"
)

// Each pair of SFUs has two independent streams, pulling only the opposite
// endpoint's local publications. The coordinator controls both allowlists.
// Node.mu protects membership, not media writes or network operations.
type bridgeRoom struct {
	self    string
	feeds   map[string]*bridgeFeed
	outputs map[string]*bridgeOutlet
	sources map[int]*peer // remote publishers, never counted as local peers
	workers sync.WaitGroup
}

type bridgeFeed struct {
	ctx    context.Context
	cancel context.CancelFunc
	self   string
	client meetingmedia.Client
	pli    chan meetingmedia.Keyframe
	last   [][mediaCount]atomic.Int64
}

type bridgeOutlet struct {
	stop   context.CancelFunc
	frames chan []byte
}

func readBridges(req *http.Request) (*meetingmedia.Bridges, bool) {
	values := req.Header.Values(meetingmedia.BridgesHeader)
	if len(values) == 0 {
		return nil, true
	}
	if req.Method != http.MethodPut || len(values) != 1 || len(values[0]) > 32<<10 {
		return nil, false
	}
	var b meetingmedia.Bridges
	d := json.NewDecoder(strings.NewReader(values[0]))
	d.DisallowUnknownFields()
	if d.Decode(&b) != nil || d.Decode(new(json.RawMessage)) != io.EOF || !validBridges(&b) {
		return nil, false
	}
	return &b, true
}

func validBridges(b *meetingmedia.Bridges) bool {
	if b.StageSize <= meetingmedia.StageSize || b.StageSize > meetingmedia.MaxStageSize || len(b.Bridges) > 31 {
		return false
	}
	seen := map[string]bool{}
	for _, origin := range append([]string{b.BridgeOrigin}, b.Bridges...) {
		canonical := strings.TrimSuffix(strings.ToLower(origin), ":443")
		if len(origin) > 512 || !meetingmedia.ValidOrigin(origin) || seen[canonical] {
			return false
		}
		seen[canonical] = true
	}
	return true
}

func (r *conference) acceptsBridges(b *meetingmedia.Bridges) bool {
	return r.stageSize == b.StageSize && (r.bridge.self == "" || r.bridge.self == b.BridgeOrigin)
}

func (b *bridgeRoom) stop() {
	for _, f := range b.feeds {
		f.cancel()
	}
	for _, out := range b.outputs {
		out.stop()
	}
	b.self, b.feeds, b.outputs, b.sources = "", nil, nil, nil
}

func (b *bridgeRoom) forget(f *bridgeFeed) bool {
	changed := false
	for slot, p := range b.sources {
		if p.remote == f {
			delete(b.sources, slot)
			changed = true
		}
	}
	return changed
}

// Apply only an accepted coordinator command, under Node.mu. Keep unchanged
// streams running through renewals and coordinator handovers.
func (n *Node) setBridges(r *conference, cfg *meetingmedia.Bridges) {
	b := &r.bridge
	if b.self == "" {
		b.self = cfg.BridgeOrigin
		b.feeds = make(map[string]*bridgeFeed)
		b.outputs = make(map[string]*bridgeOutlet)
		b.sources = make(map[int]*peer)
	}
	changed := false
	for origin, f := range b.feeds {
		if slices.Contains(cfg.Bridges, origin) {
			continue
		}
		delete(b.feeds, origin)
		f.cancel()
		b.forget(f)
		if out := b.outputs[origin]; out != nil {
			delete(b.outputs, origin)
			out.stop()
		}
		changed = true
	}
	if changed {
		r.updateRoutes()
	}
	for _, origin := range cfg.Bridges {
		if b.feeds[origin] != nil {
			continue
		}
		ctx, cancel := context.WithCancel(r.ctx)
		f := &bridgeFeed{
			ctx: ctx, cancel: cancel, self: b.self,
			client: meetingmedia.Client{Origin: origin, HTTP: n.http, Token: n.token},
			pli:    make(chan meetingmedia.Keyframe, r.stageSize*2),
			last:   make([][mediaCount]atomic.Int64, r.stageSize),
		}
		b.feeds[origin] = f
		b.workers.Go(func() { n.pullBridge(r, f) })
		b.workers.Go(func() { f.relayPLI(r.id) })
	}
}

func (n *Node) serveBridge(w http.ResponseWriter, req *http.Request, id string) {
	origin := req.Header.Get(bridgeOriginHeader)
	n.mu.Lock()
	r := n.rooms[id]
	if r == nil || r.bridge.feeds[origin] == nil || r.bridge.self != req.Header.Get(bridgeTargetHeader) ||
		strconv.Itoa(r.stageSize) != req.Header.Get(bridgeSizeHeader) || len(r.peers) == 0 {
		n.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithCancel(req.Context())
	if old := r.bridge.outputs[origin]; old != nil {
		old.stop()
	}
	out := &bridgeOutlet{stop: cancel, frames: make(chan []byte, 256)}
	r.bridge.outputs[origin] = out
	r.updateRoutes()
	n.mu.Unlock()
	defer func() {
		cancel()
		n.mu.Lock()
		if r.bridge.outputs[origin] == out {
			delete(r.bridge.outputs, origin)
			r.updateRoutes()
		}
		n.mu.Unlock()
	}()
	w.Header().Set("Content-Type", bridgeType)
	ctrl := http.NewResponseController(w)
	if ctrl.Flush() != nil {
		return
	}
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	var heartbeat [bridgeHeader]byte
	for {
		var frame []byte
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			frame = heartbeat[:]
		case frame = <-out.frames:
		}
		if ctx.Err() != nil {
			return
		}
		_ = ctrl.SetWriteDeadline(time.Now().Add(4 * time.Second))
		if _, err := w.Write(frame); err != nil || ctrl.Flush() != nil {
			return
		}
		_ = ctrl.SetWriteDeadline(time.Time{})
	}
}

func (n *Node) pullBridge(r *conference, f *bridgeFeed) {
	retry := 250 * time.Millisecond
	for f.ctx.Err() == nil {
		if n.readBridge(r, f) {
			retry = 250 * time.Millisecond
		}
		n.mu.Lock()
		if r.bridge.forget(f) {
			r.updateRoutes()
		}
		n.mu.Unlock()
		select {
		case <-f.ctx.Done():
			return
		case <-time.After(retry):
			retry = min(2*retry, 3*time.Second)
		}
	}
}

func (n *Node) readBridge(r *conference, f *bridgeFeed) bool {
	// Flushes and periodic empty frames keep a quiet link alive. A silent
	// partition must eventually reconnect even when TCP does not close.
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	timeout := time.AfterFunc(12*time.Second, cancel)
	defer timeout.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.client.Origin+meetingmedia.Path+r.id+"/bridge", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+f.client.Token)
	req.Header.Set(bridgeOriginHeader, f.self)
	req.Header.Set(bridgeTargetHeader, f.client.Origin)
	req.Header.Set(bridgeSizeHeader, strconv.Itoa(r.stageSize))
	res, err := f.client.HTTP.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != bridgeType {
		return false
	}
	n.consumeBridge(r, f, res.Body, timeout)
	return true
}

func (f *bridgeFeed) requestKeyframe(slot, media int) {
	last := &f.last[slot][media]
	prev, now := last.Load(), time.Now().UnixNano()
	if now-prev >= int64(400*time.Millisecond) && last.CompareAndSwap(prev, now) {
		select {
		case f.pli <- meetingmedia.Keyframe{Slot: slot, Medium: media}:
		default:
		}
	}
}

func (f *bridgeFeed) relayPLI(room string) {
	for {
		select {
		case <-f.ctx.Done():
			return
		case request := <-f.pli:
			ctx, cancel := context.WithTimeout(f.ctx, time.Second)
			_ = f.client.Call(ctx, http.MethodPost, room+"/keyframe", request, nil)
			cancel()
		}
	}
}
