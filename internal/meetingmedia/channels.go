// SPDX-License-Identifier: Apache-2.0
package meetingmedia

import (
	"net/http"
	"strconv"
	"strings"
)

const AudioHeader = "X-Tayga-Audio-Channels"
const AllChannels = 1<<10 - 1

// Bit 0 is the main floor. An explicit zero mask silences that direction.
// An omitted assignment keeps the original conference-wide audio.
type AudioChannels struct {
	Send   uint16 `json:"send"`
	Listen uint16 `json:"listen"`
}

func (a *AudioChannels) Effective() AudioChannels {
	if a == nil {
		return AudioChannels{Send: 1, Listen: 1}
	}
	return *a
}
func (a *AudioChannels) Valid() bool {
	return a == nil || a.Send <= AllChannels && a.Listen <= AllChannels
}
func (a AudioChannels) Header() string {
	return strconv.Itoa(int(a.Send)) + "/" + strconv.Itoa(int(a.Listen))
}
func ReadChannels(h http.Header) (*AudioChannels, bool) {
	values := h.Values(AudioHeader)
	if len(values) == 0 {
		return nil, true
	}
	if len(values) != 1 {
		return nil, false
	}
	left, right, ok := strings.Cut(values[0], "/")
	a, e1 := strconv.ParseUint(left, 10, 10)
	b, e2 := strconv.ParseUint(right, 10, 10)
	channels := &AudioChannels{Send: uint16(a), Listen: uint16(b)}
	return channels, ok && e1 == nil && e2 == nil && channels.Header() == values[0]
}

// Clone the command client so another peer cannot inherit a channel mask.
func (c Client) WithAudio(a *AudioChannels) Client {
	c.audio = a
	return c
}
