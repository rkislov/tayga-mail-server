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
	"strings"
)

const (
	StageSize        = 20
	WebinarStageSize = 6
	MaxAudience      = 1000
	MaxOfferSize     = 256 << 10
	Path             = "/internal/v1/meetings/"
)

var (
	ErrUnavailable = errors.New("media node unavailable")
	ErrNotFound    = errors.New("media connection not found")
	ErrCapacity    = errors.New("media node is at capacity")
	ErrInvalid     = errors.New("invalid media request")
	ErrConflict    = errors.New("media connection already exists")
)

type Offer struct {
	SDP       string `json:"sdp"`
	Slot      int    `json:"slot"`                 // -1 subscribes to the stage without publishing.
	StageSize int    `json:"stage_size,omitempty"` // Legacy coordinators omit this for six-slot sessions.
	Upstream  string `json:"upstream,omitempty"`
}

type Answer struct {
	SDP string `json:"sdp"`
}

type Keyframe struct {
	Slot   int `json:"slot"`
	Medium int `json:"medium"`
}

type Client struct {
	Origin string
	Token  string
	HTTP   *http.Client
}

type Health struct {
	Ready       bool   `json:"ready"`
	Rooms       int    `json:"rooms"`
	Peers       int    `json:"peers"`
	Capacity    int    `json:"capacity"`
	CascadeDrop uint64 `json:"cascade_packets_dropped"`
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
	var answer Answer
	err := c.Call(ctx, http.MethodPost, room+"/peers/"+id, offer, &answer)
	if err == nil && strings.TrimSpace(answer.SDP) == "" {
		return "", ErrUnavailable
	}
	return answer.SDP, err
}

func (c Client) Call(ctx context.Context, method, path string, input, result any) error {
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
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return res, nil
	}
	_ = res.Body.Close()
	switch res.StatusCode {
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
