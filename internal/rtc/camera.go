// SPDX-License-Identifier: Apache-2.0
package rtc

import (
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// Each native format is explicitly negotiated alongside VP8. An older
// gateway may only opt into AVC. Browsers never get this treatment just
// because their ordinary SDP mentions H.264 or H.265.
const CameraAttribute = "a=x-tayga-camera:avc-vp8-1"
const HEVCAttribute = "a=x-tayga-hevc:main-vp8-1"
const RequestVP8 = "TVP8"
const CameraPT = 102
const HEVCPT = 104
const cameraParams = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"
const hevcParams = "profile-id=1;level-id=93;tier-flag=0;tx-mode=SRST"

type CameraSet struct{ AVC, HEVC bool }

func (s CameraSet) Attributes() string {
	var a string
	if s.AVC {
		a += CameraAttribute + "\r\n"
	}
	if s.HEVC {
		a += HEVCAttribute + "\r\n"
	}
	return a
}

func CameraOffer(wire string) CameraSet {
	var offer sdp.SessionDescription
	if (!strings.Contains(wire, "\r\n"+CameraAttribute+"\r\n") && !strings.Contains(wire, "\r\n"+HEVCAttribute+"\r\n")) || offer.UnmarshalString(wire) != nil {
		return CameraSet{}
	}
	avc, _ := offer.Attribute("x-tayga-camera")
	hevc, _ := offer.Attribute("x-tayga-hevc")
	set := CameraSet{AVC: avc == "avc-vp8-1", HEVC: hevc == "main-vp8-1"}
	video := false
	for _, m := range offer.MediaDescriptions {
		if m.MediaName.Media != "video" {
			continue
		}
		video = true
		has := func(pt, mime, fmtp string) bool {
			if !slices.Contains(m.MediaName.Formats, pt) {
				return false
			}
			rtpmap, params := false, fmtp == ""
			for _, attr := range m.Attributes {
				if !strings.HasPrefix(attr.Value, pt+" ") {
					continue
				}
				switch attr.Key {
				case "rtpmap":
					if rtpmap || !strings.EqualFold(attr.Value, pt+" "+mime+"/90000") {
						return false
					}
					rtpmap = true
				case "fmtp":
					if fmtp != "" && (params || attr.Value != pt+" "+fmtp) {
						return false
					}
					params = true
				}
			}
			return rtpmap && params
		}
		if !has("96", "VP8", "") {
			return CameraSet{}
		}
		set.AVC = set.AVC && has(strconv.Itoa(CameraPT), "H264", cameraParams)
		set.HEVC = set.HEVC && has(strconv.Itoa(HEVCPT), "H265", hevcParams)
	}
	if !video {
		return CameraSet{}
	}
	return set
}

var cameraCodecs = [...]webrtc.RTPCodecParameters{
	{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: cameraParams}, PayloadType: CameraPT},
	{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH265, ClockRate: 90000, SDPFmtpLine: hevcParams}, PayloadType: HEVCPT},
}

func (s CameraSet) allows(pt webrtc.PayloadType) bool {
	return pt == CameraPT && s.AVC || pt == HEVCPT && s.HEVC
}

func (s CameraSet) Register(engine *webrtc.MediaEngine, feedback []webrtc.RTCPFeedback) error {
	for _, codec := range cameraCodecs {
		if !s.allows(codec.PayloadType) {
			continue
		}
		codec.RTCPFeedback = feedback
		if err := engine.RegisterCodec(codec, webrtc.RTPCodecTypeVideo); err != nil {
			return err
		}
	}
	return nil
}

// Packet writers share one sender and SRTP context. Binding VP8 first
// keeps negotiation with a previous version of the SFU possible.
type CameraTrack struct {
	*webrtc.TrackLocalStaticRTP
	native  [2]*webrtc.TrackLocalStaticRTP
	enabled [2]atomic.Bool
}

func (s CameraSet) Track(base *webrtc.TrackLocalStaticRTP) (*CameraTrack, error) {
	t := &CameraTrack{TrackLocalStaticRTP: base}
	for i, codec := range cameraCodecs {
		if !s.allows(codec.PayloadType) {
			continue
		}
		track, err := webrtc.NewTrackLocalStaticRTP(codec.RTPCodecCapability, base.ID(), base.StreamID())
		if err != nil {
			return nil, err
		}
		t.native[i] = track
	}
	return t, nil
}

func (c *CameraTrack) Writer(pt uint8) *webrtc.TrackLocalStaticRTP {
	if c != nil {
		for i := range cameraCodecs {
			if uint8(cameraCodecs[i].PayloadType) == pt && c.enabled[i].Load() {
				return c.native[i]
			}
		}
	}
	return nil
}

func (c *CameraTrack) Bind(ctx webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	primary, err := c.TrackLocalStaticRTP.Bind(ctx)
	if err != nil {
		return primary, err
	}
	for i, track := range c.native {
		if track == nil {
			continue
		}
		if codec, e := track.Bind(ctx); e == nil {
			if codec.PayloadType == cameraCodecs[i].PayloadType {
				c.enabled[i].Store(true)
			} else {
				_ = track.Unbind(ctx)
			}
		}
	}
	return primary, nil
}

func (c *CameraTrack) Unbind(ctx webrtc.TrackLocalContext) error {
	for i, track := range c.native {
		if c.enabled[i].Swap(false) {
			_ = track.Unbind(ctx)
		}
	}
	return c.TrackLocalStaticRTP.Unbind(ctx)
}
