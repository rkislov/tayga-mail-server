// Package meetingmedia defines the private HTTP protocol between Tayga and SFU nodes.
package meetingmedia

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

const (
	StageSize         = 20
	MaxStageSize      = 500
	SubscriptionSize  = 6
	WebinarStageSize  = 6
	MaxAudience       = 1000
	MaxVideoWindows   = 100
	MaxOfferSize      = 1 << 20 // Up to 105 bundled m-lines, including browser codec capabilities.
	SpeakerHeader     = "X-Tayga-Active-Speaker"
	Path              = "/internal/v1/meetings/"
	GenerationHeader  = "X-Tayga-Meeting-Generation"
	IncarnationHeader = "X-Tayga-Meeting-Incarnation"
)

var (
	ErrUnavailable = errors.New("media node unavailable")
	ErrNotFound    = errors.New("media connection not found")
	ErrCapacity    = errors.New("media node is at capacity")
	ErrInvalid     = errors.New("invalid media request")
	ErrConflict    = errors.New("media connection already exists")
	ErrGeneration  = errors.New("media node did not confirm meeting generation")
)

type Offer struct {
	SpeakerName  string         `json:"speaker_name,omitempty"` // Set by the meeting coordinator, never read from SDP.
	BridgeOrigin string         `json:"bridge_origin,omitempty"`
	Bridges      []string       `json:"bridges,omitempty"`
	Audio        *AudioChannels `json:"-"` // only trusted coordinator headers may set this
	VideoWindows int            `json:"video_windows,omitempty"`
	SDP          string         `json:"sdp"`
	Slot         int            `json:"slot"`                 // -1 subscribes to the stage without publishing.
	StageSize    int            `json:"stage_size,omitempty"` // Legacy coordinators omit this for six-slot sessions.
	Upstream     string         `json:"upstream,omitempty"`
}

// A zero value keeps the original fixed bundles. Enhanced receivers get
// a mix-minus track and one screen independently of their camera count.
func ValidVideoWindows(stageSize, count int) bool {
	return count == 0 || stageSize > StageSize && (count == SubscriptionSize || count == 50 || count == MaxVideoWindows)
}

type Answer struct {
	SDP string `json:"sdp"`
}

// ReceiveCount is the number of remote (audio, camera, screen) bundles.
// Large rooms subscribe by position, independent of the publisher's slot.
func ReceiveCount(stageSize, slot int) int {
	if stageSize > StageSize {
		return SubscriptionSize
	}
	if slot >= 0 {
		return stageSize - 1
	}
	return stageSize
}

type Subscriptions struct {
	Slots []int `json:"slots"`
}

type Keyframe struct {
	Slot   int `json:"slot"`
	Medium int `json:"medium"`
}

type Client struct {
	bridges *Bridges
	audio   *AudioChannels
	Origin  string
	Token   string
	HTTP    *http.Client
	// Set together only on the command-local coordinator client.
	Generation  int64
	Incarnation string
}

type Health struct {
	GenerationInventory bool   `json:"generation_inventory"`
	Ready               bool   `json:"ready"`
	Rooms               int    `json:"rooms"`
	Peers               int    `json:"peers"`
	Capacity            int    `json:"capacity"`
	CascadeDrop         uint64 `json:"cascade_packets_dropped"`
}

func (c Client) Health(ctx context.Context) (Health, error) {
	var health Health
	res, err := c.request(ctx, http.MethodGet, "/healthz", nil)
	if err != nil {
		return health, err
	}
	defer res.Body.Close()
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&health); err != nil {
		return Health{}, ErrUnavailable
	}
	return health, nil
}

func ValidOrigin(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		u.Path == "" && u.RawQuery == "" && u.Fragment == "" && !u.ForceQuery
}

func (c Client) Connect(ctx context.Context, room, id string, offer Offer) (string, error) {
	if c.Generation != 0 || c.Incarnation != "" {
		// Check support before sending an offer. An old SFU would ignore
		// unknown headers and create an unprotected peer.
		if err := c.Advance(ctx, room); err != nil {
			// No POST was sent. The caller must not issue a compensating
			// DELETE against a server that has not confirmed the floor.
			return "", errors.Join(ErrGeneration, err)
		}
	}
	var answer Answer
	if offer.BridgeOrigin != "" || offer.Bridges != nil {
		c.bridges = &Bridges{BridgeOrigin: offer.BridgeOrigin, Bridges: offer.Bridges, StageSize: offer.StageSize}
	}
	err := c.Call(ctx, http.MethodPost, room+"/peers/"+id, offer, &answer)
	if err == nil && strings.TrimSpace(answer.SDP) == "" {
		return "", ErrUnavailable
	}
	return answer.SDP, err
}

// Advance raises the room's generation floor without creating a peer or
// extending any existing lease. Repeating an acknowledged claim is safe.
func (c Client) Advance(ctx context.Context, room string) error {
	if c.Generation <= 0 {
		return ErrInvalid
	}
	return c.Call(ctx, http.MethodPut, room+"/generation", nil, nil)
}

func (c Client) Call(ctx context.Context, method, path string, input, result any) error {
	return c.call(ctx, method, path, input, result, nil)
}

func (c Client) Refresh(ctx context.Context, room, session string, input any) (string, error) {
	var speaker string
	err := c.call(ctx, http.MethodPut, room+"/peers/"+session, input, nil, &speaker)
	return speaker, err
}

func (c Client) call(ctx context.Context, method, path string, input, result any, speaker *string) error {
	var body io.Reader
	if input != nil {
		wire, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(wire)
	}
	response, err := c.Request(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if speaker != nil {
		*speaker = response.Header.Get(SpeakerHeader)
	}
	if result == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 2*MaxOfferSize)).Decode(result); err != nil {
		return ErrUnavailable
	}
	return nil
}

func (c Client) Request(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	return c.request(ctx, method, Path+path, body)
}

func (c Client) request(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.Origin+path, body)
	if err != nil {
		return nil, ErrInvalid
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if c.bridges != nil && method == http.MethodPut && strings.Contains(path, "/peers/") {
		wire, err := json.Marshal(c.bridges)
		if err != nil {
			return nil, ErrInvalid
		}
		req.Header.Set(BridgesHeader, string(wire))
	}
	if c.audio != nil && strings.Contains(path, "/peers/") && (method == http.MethodPost || method == http.MethodPut) {
		if !c.audio.Valid() {
			return nil, ErrInvalid
		}
		req.Header.Set(AudioHeader, c.audio.Header())
	}
	versioned := strings.HasPrefix(path, Path) && (c.Generation != 0 || c.Incarnation != "")
	if versioned {
		boot, err := uuid.Parse(c.Incarnation)
		if err != nil || boot == uuid.Nil || boot.String() != c.Incarnation || c.Generation < 1 {
			return nil, ErrInvalid
		}
		req.Header.Set(GenerationHeader, strconv.FormatInt(c.Generation, 10))
		req.Header.Set(IncarnationHeader, c.Incarnation)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	ok := res.StatusCode >= 200 && res.StatusCode < 300
	if versioned && (ok || res.StatusCode == http.StatusNotFound) {
		// Never treat an old server's plain 404 as proof that a member left.
		for _, name := range []string{GenerationHeader, IncarnationHeader} {
			if len(res.Header.Values(name)) != 1 || res.Header.Get(name) != req.Header.Get(name) {
				res.Body.Close()
				return nil, ErrGeneration
			}
		}
	}
	if ok && c.bridges != nil && strings.Contains(path, "/peers/") && res.Header.Get(BridgesHeader) != "1" {
		res.Body.Close()
		return nil, ErrUnavailable
	}
	if ok && req.Header.Get(AudioHeader) != "" && res.Header.Get(AudioHeader) != req.Header.Get(AudioHeader) {
		res.Body.Close()
		return nil, ErrUnavailable
	}
	if ok {
		return res, nil
	}
	_ = res.Body.Close()
	switch res.StatusCode {
	case http.StatusPreconditionFailed:
		return nil, ErrGeneration
	case http.StatusNotFound:
		return nil, ErrNotFound
	case http.StatusBadRequest:
		return nil, ErrInvalid
	case http.StatusConflict:
		return nil, ErrConflict
	case http.StatusTooManyRequests:
		return nil, ErrCapacity
	default:
		return nil, ErrUnavailable
	}
}
