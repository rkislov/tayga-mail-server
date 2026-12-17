// SPDX-License-Identifier: Apache-2.0
package rtc

import (
	"strings"
	"testing"
)

func TestDualOffer(t *testing.T) {
	prefix := "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n"
	lane := "m=video 9 UDP/TLS/RTP/SAVPF 96 102\r\na=rtpmap:96 VP8/90000\r\na=rtpmap:102 H264/90000\r\na=fmtp:102 " + cameraParams + "\r\n"
	valid := prefix + CameraAttribute + "\r\n" + lane
	if !CameraOffer(valid).AVC {
		t.Fatal("compatible offer rejected")
	}
	h := strings.Replace(lane, "96 102", "96 102 104", 1) + "a=rtpmap:104 H265/90000\r\na=fmtp:104 " + hevcParams + "\r\n"
	both := CameraSet{AVC: true, HEVC: true}
	wire := prefix + both.Attributes() + h + h
	if CameraOffer(wire) != both || CameraOffer(prefix+CameraAttribute+"\r\n"+h).HEVC ||
		CameraOffer(strings.Replace(wire, "level-id=93", "level-id=120", 1)).HEVC ||
		CameraOffer(wire+lane).HEVC || CameraOffer(wire+"a=rtpmap:104 H264/90000\r\n").HEVC {
		t.Fatal("invalid HEVC negotiation")
	}
	for _, wire := range []string{
		prefix + lane, prefix + lane + CameraAttribute + "\r\n", prefix + CameraAttribute + "\r\n",
		strings.Replace(valid, "42e01f", "64001f", 1),
		strings.Replace(valid, "96 VP8", "96 VP9", 1),
		strings.Replace(valid, "96 102", "96", 1),
		strings.Replace(valid, "packetization-mode=1", "packetization-mode=0", 1),
		valid + strings.Replace(lane, "102 H264", "102 VP9", 1),
	} {
		if CameraOffer(wire).AVC {
			t.Errorf("incompatible offer accepted %q", wire)
		}
	}
}
