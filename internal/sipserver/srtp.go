package sipserver

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/netip"
	"strconv"
	"strings"

	"github.com/pion/sdp/v3"
	"github.com/pion/srtp/v3"
)

const sdesSuite = "AES_CM_128_HMAC_SHA1_80"

func (e *mediaEnd) setSecure(secure bool) {
	e.secure, e.tag, e.localKey, e.remoteKey = secure, "", "", ""
	for i := range e.streams {
		stream := &e.streams[i]
		stream.mu.Lock()
		stream.secure, stream.inbound, stream.outbound = secure, nil, nil
		stream.maxPackets, stream.received = 0, 0
		stream.signaled, stream.latched = netip.AddrPort{}, netip.AddrPort{}
		stream.mu.Unlock()
	}
}

func (e *mediaEnd) acceptSDP(audio *sdp.MediaDescription, sessionAttrs []sdp.Attribute) error {
	profile := strings.Join(audio.MediaName.Protos, "/")
	if !e.secure {
		if _, ok := audio.Attribute("crypto"); ok || profile != "RTP/AVP" {
			return errors.New("SRTP requires SIP TLS")
		}
		return nil
	}
	if profile != "RTP/SAVP" {
		return errors.New("SRTP required on SIP TLS")
	}
	for _, attrs := range [][]sdp.Attribute{audio.Attributes, sessionAttrs} {
		for _, attribute := range attrs {
			if attribute.Key != "crypto" {
				continue
			}
			fields := strings.Fields(attribute.Value)
			if len(fields) != 3 || fields[1] != sdesSuite {
				continue
			}
			tag, err := strconv.ParseUint(fields[0], 10, 31)
			text, ok := strings.CutPrefix(fields[2], "inline:")
			if err != nil || tag == 0 || !ok || (e.tag != "" && e.tag != fields[0]) {
				continue
			}
			key, limit, hasLimit := strings.Cut(text, "|")
			var maxPackets uint64
			if hasLimit {
				maxPackets, err = sdesLifetime(limit)
				if err != nil {
					continue
				}
			}
			material, err := base64.StdEncoding.Strict().DecodeString(key)
			if err != nil || len(material) != 30 {
				continue
			}
			if e.remoteKey == text {
				return nil
			}
			for i := range e.streams {
				crypto, err := srtp.CreateContext(material[:16], material[16:], srtp.ProtectionProfileAes128CmHmacSha1_80,
					srtp.SRTPReplayProtection(128), srtp.SRTCPReplayProtection(128))
				if err != nil {
					return errors.New("invalid SRTP parameters")
				}
				stream := &e.streams[i]
				stream.mu.Lock()
				stream.inbound = crypto
				stream.maxPackets, stream.received = maxPackets, 0
				stream.mu.Unlock()
			}
			e.tag, e.remoteKey = fields[0], text
			return nil
		}
	}
	return errors.New("no compatible SRTP key")
}

func (e *mediaEnd) securitySDP() (profile, attribute string) {
	if !e.secure {
		return "RTP/AVP", ""
	}
	if e.localKey == "" {
		var material [30]byte
		rand.Read(material[:])
		for i := range e.streams {
			crypto, err := srtp.CreateContext(material[:16], material[16:], srtp.ProtectionProfileAes128CmHmacSha1_80)
			if err != nil {
				return "RTP/SAVP", ""
			}
			stream := &e.streams[i]
			stream.mu.Lock()
			stream.outbound = crypto
			stream.mu.Unlock()
		}
		e.localKey = base64.StdEncoding.EncodeToString(material[:])
	}
	if e.tag == "" {
		e.tag = "1"
	}
	return "RTP/SAVP", e.tag + " " + sdesSuite + " inline:" + e.localKey
}

func sdesLifetime(value string) (uint64, error) {
	if exponent, ok := strings.CutPrefix(value, "2^"); ok {
		power, err := strconv.ParseUint(exponent, 10, 8)
		if err == nil && power <= 48 {
			return uint64(1) << power, nil
		}
	} else {
		count, err := strconv.ParseUint(value, 10, 64)
		if err == nil && count > 0 && count <= 1<<48 {
			return count, nil
		}
	}
	return 0, errors.New("unsupported SRTP lifetime or MKI")
}
