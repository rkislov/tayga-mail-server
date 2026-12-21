// SPDX-License-Identifier: Apache-2.0
// Tayga terminates the SDP, guest, SIP/H.323 and archive protocols. Each
// participant has a separate LiveKit transport. A downlink may write only
// to the corresponding client's negotiated transceivers.
package mediaserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	sdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

type Gomon struct {
	origin, token string
}

func localOrTLS(raw string, ws bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return false
	}
	proto := "http"
	if ws {
		proto = "ws"
	}
	return u.Scheme == proto+"s" || (u.Scheme == proto && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

func GomonFromEnv() (*Gomon, error) {
	a := &Gomon{origin: os.Getenv("TAYGA_GOMON_MEDIA_URL"), token: os.Getenv("TAYGA_GOMON_MEDIA_TOKEN")}
	if !localOrTLS(a.origin, false) || len(a.token) < 32 || strings.ContainsAny(a.token, " \r\n\t") {
		return nil, errors.New("set TAYGA_GOMON_MEDIA_URL and TAYGA_GOMON_MEDIA_TOKEN")
	}
	return a, nil
}

var grants = &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type mediaGrant struct{ URL, Token string }

func (a *Gomon) grant(ctx context.Context, r *conference, id string, slot int) (mediaGrant, error) {
	var g mediaGrant
	b, _ := json.Marshal(map[string]any{"instance": r.instance, "room": r.id, "peer": id, "slot": slot})
	req, err := http.NewRequestWithContext(ctx, "POST", a.origin+"/v1/integrations/tayga/media", bytes.NewReader(b))
	if err != nil {
		return g, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := grants.Do(req)
	if err != nil {
		return g, meetingmedia.ErrUnavailable
	}
	defer res.Body.Close()
	wire, err := io.ReadAll(io.LimitReader(res.Body, 8193))
	if err != nil || res.StatusCode != 200 || len(wire) > 8192 || json.Unmarshal(wire, &g) != nil || !localOrTLS(g.URL, true) || g.Token == "" {
		return mediaGrant{}, meetingmedia.ErrUnavailable
	}
	return g, nil
}

type gomonPeer struct {
	demand, done chan struct{}
	imported     *peer
	room         *sdk.Room
	id           string
	slot         int
	owner        *peer
	active       atomic.Bool
	tracks       [mediaCount]*sdk.LocalTrack
}

// Use the level-aware Pion adapter. Debugf must not reflect over mutable
// RTP receivers while another goroutine negotiates a remote description.
var mediaLogger = sync.OnceValues(func() (logger.ZapLogger, error) {
	l, err := logger.NewZapLogger(&logger.Config{Level: "warn", JSON: true})
	if err == nil {
		sdk.SetLogger(l)
	}
	return l, err
})

func (r *conference) joinGomon(ctx context.Context, p *peer, slot int, imported *peer, lost func()) (*gomonPeer, error) {
	link := &gomonPeer{id: uuid.NewString(), slot: slot, owner: p, imported: imported, done: make(chan struct{})}
	grant, err := r.gomon.grant(ctx, r, link.id, slot)
	if err != nil {
		return nil, err
	}
	cb := sdk.NewRoomCallback()
	cb.OnDisconnected = func() {
		if link.active.Swap(false) {
			close(link.done)
			r.origins.Delete(link.id)
			go lost()
		}
	}
	tiles := p != nil && r.stageSize > meetingmedia.StageSize
	if tiles {
		link.demand = make(chan struct{}, 1)
		cb.OnTrackPublished = func(*sdk.RemoteTrackPublication, *sdk.RemoteParticipant) { link.refresh() }
		cb.OnReconnected = link.refresh
	}
	if p != nil {
		cb.OnTrackSubscribed = func(track *webrtc.TrackRemote, pub *sdk.RemoteTrackPublication, rp *sdk.RemoteParticipant) {
			go r.downlink(link, track, pub.Source(), rp.Identity())
		}
	}
	log, e := mediaLogger()
	if e != nil {
		return nil, e
	}
	opts := []sdk.ConnectOption{sdk.WithLogger(log), sdk.WithDisableRegionDiscovery(), sdk.WithSinglePeerConnection(), sdk.WithAutoSubscribe(p != nil && !tiles), sdk.WithConnectTimeout(5 * time.Second)}
	if slot >= 0 {
		for media, kind := range []livekit.TrackSource{livekit.TrackSource_MICROPHONE, livekit.TrackSource_CAMERA, livekit.TrackSource_SCREEN_SHARE} {
			codec := vp8
			if media == audioMedia {
				codec = opus
			}
			tr, e := sdk.NewLocalTrack(codec, sdk.WithRTCPHandler(func(pkt rtcp.Packet) {
				switch pkt.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					if media != audioMedia {
						r.requestKeyframe(slot, media)
					}
				}
			}))
			if e != nil {
				return nil, e
			}
			link.tracks[media] = tr
			opts = append(opts, sdk.WithTrack(tr, &sdk.TrackPublicationOptions{Name: trackNames[media], Source: kind}))
		}
	}
	link.room = sdk.NewRoom(cb)
	link.active.Store(true)
	if slot >= 0 {
		r.origins.Store(link.id, link)
	}
	if err = link.room.JoinWithContextAndToken(ctx, grant.URL, grant.Token, opts...); err != nil || !link.active.Load() {
		r.closeGomon(link)
		return nil, meetingmedia.ErrUnavailable
	}
	if tiles {
		go link.reconcile(r)
		link.refresh()
	}
	return link, nil
}

func (r *conference) closeGomon(link *gomonPeer) {
	if link != nil && link.active.Swap(false) {
		close(link.done)
		r.origins.Delete(link.id)
		go link.room.Disconnect()
	}
}

func (link *gomonPeer) write(media int, packet *rtp.Packet) bool {
	if link == nil || !link.active.Load() || link.tracks[media] == nil {
		return false
	}
	out := *packet
	out.Extension = false
	out.Extensions = nil
	out.CSRC = nil
	out.Padding = false
	out.PaddingSize = 0
	out.Header.PaddingSize = 0
	return link.tracks[media].WriteRTP(&out, nil) == nil
}

// Imported bridges and cascades publish once per source. A new source or
// reconnect gets a fresh identity, so late packets cannot occupy a reused slot.
type importTrack struct {
	mu       sync.Mutex
	link     *gomonPeer
	source   *peer
	versions [mediaCount]uint64
	retry    time.Time
}

func (r *conference) importPacket(source *peer, slot, media int, version uint64, packet *rtp.Packet) {
	v, ok := r.imports.Load(slot)
	if !ok {
		v, _ = r.imports.LoadOrStore(slot, &importTrack{})
	}
	in := v.(*importTrack)
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.versions[media] > version {
		return
	}
	if in.source != source || (in.versions[media] != 0 && in.versions[media] != version) {
		r.closeGomon(in.link)
		in.link = nil
		in.source = source
		in.versions = [mediaCount]uint64{}
	}
	in.versions[media] = version
	if in.link == nil || !in.link.active.Load() {
		if time.Now().Before(in.retry) {
			return
		}
		ctx, cancel := context.WithTimeout(r.ctx, 6*time.Second)
		defer cancel()
		var err error
		in.link, err = r.joinGomon(ctx, nil, slot, source, func() {})
		if err != nil {
			in.retry = time.Now().Add(time.Second)
			r.dropped.Add(1)
			return
		}
		link := in.link
		go func() {
			select {
			case <-r.ctx.Done():
				r.closeGomon(link)
			case <-link.done:
			}
		}()
	}
	if !in.link.write(media, packet) {
		r.dropped.Add(1)
	}
}

func (r *conference) downlink(dst *gomonPeer, track *webrtc.TrackRemote, kind livekit.TrackSource, identity string) {
	v, ok := r.origins.Load(identity)
	if !ok {
		return
	}
	src := v.(*gomonPeer)
	media := audioMedia
	switch kind {
	case livekit.TrackSource_MICROPHONE:
	case livekit.TrackSource_CAMERA:
		media = cameraMedia
	case livekit.TrackSource_SCREEN_SHARE:
		media = screenMedia
	default:
		return
	}
	slot, target := src.slot, dst.owner
	version := r.version.Add(1)
	for {
		packet, _, err := track.ReadRTP()
		if err != nil || !dst.active.Load() || !src.active.Load() {
			return
		}
		if len(packet.Payload) == 0 || !target.ready.Load() {
			continue
		}
		routes := r.routes.Load()
		publisher := routes.stages[slot]
		if (src.owner != nil && publisher != src.owner) || (src.owner == nil && publisher != src.imported) {
			continue
		}
		if media == audioMedia {
			send := uint16(1)
			if publisher != nil {
				send = publisher.channels.Load().Effective().Send
			}
			if target.windows > 0 || target.channels.Load().Effective().Listen&send == 0 {
				continue
			}
		}
		if r.stageSize <= meetingmedia.StageSize {
			if out := target.receives[slot][media]; out != nil {
				out.forward(nil, version, packet, media)
			}
		} else if selection := target.selection.Load(); selection != nil {
			for lane, sub := range selection {
				if sub != nil && sub.slot == slot {
					if out := target.receives[lane][media]; out != nil {
						out.forward(sub, version, packet, media)
					}
				}
			}
		}
	}
}

func configuredGomon(opts *Options) error {
	if opts.Gomon == nil && (os.Getenv("TAYGA_GOMON_MEDIA_URL") != "" || os.Getenv("TAYGA_GOMON_MEDIA_TOKEN") != "") {
		g, err := GomonFromEnv()
		if err != nil {
			return err
		}
		opts.Gomon = g
	}
	return nil
}

// The coordinator can change tiles without a new SDP offer. Coalesce changes
// outside Node.mu, request only selected tracks and also filter arriving RTP
// against the latest selection (there may be packets in flight).
func (g *gomonPeer) refresh() {
	if g == nil || g.demand == nil {
		return
	}
	select {
	case g.demand <- struct{}{}:
	default:
	}
}
func (g *gomonPeer) reconcile(r *conference) {
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	retry := time.NewTicker(4 * time.Second)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.done:
			return
		case <-g.demand:
		case <-retry.C:
		}
		if !g.active.Load() {
			return
		}
		selected := g.owner.selection.Load()
		for _, rp := range g.room.GetRemoteParticipants() {
			value, ok := r.origins.Load(rp.Identity())
			if !ok {
				continue
			}
			src := value.(*gomonPeer)
			for _, track := range rp.TrackPublications() {
				pub, ok := track.(*sdk.RemoteTrackPublication)
				if !ok {
					continue
				}
				want := false
				if selected != nil {
					for lane, s := range selected {
						if s != nil && s.slot == src.slot {
							want = g.owner.windows == 0 || pub.Source() == livekit.TrackSource_CAMERA || (pub.Source() == livekit.TrackSource_SCREEN_SHARE && lane == 0)
							if want {
								break
							}
						}
					}
				}
				if pub.IsSubscribed() != want {
					_ = pub.SetSubscribed(want)
				}
			}
		}
	}
}
