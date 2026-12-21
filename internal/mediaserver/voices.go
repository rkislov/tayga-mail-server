// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"math"
	"strconv"
	"strings"
)

// Anonymous speaker groups live only for one caption run or recording part.
// Each microphone has its own numbering. Never put the vectors into an event,
// archive, log, or a persistent voice registry.
type microphoneVoices map[string][][]float32

func (v microphoneVoices) assign(id string, sample []float32) int {
	if len(sample) != 192 || (v[id] == nil && len(v) >= 512) {
		return 0
	}
	var norm float64
	for _, x := range sample {
		norm += float64(x) * float64(x)
	}
	if norm < 1e-12 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return 0
	}
	scale := float32(1 / math.Sqrt(norm))
	for i := range sample {
		sample[i] *= scale
	}
	var best float32
	index := 0
	for i, ref := range v[id] {
		var score float32
		for j, x := range sample {
			score += x * ref[j]
		}
		if score > best {
			best, index = score, i+1
		}
	}
	// Avoid inventing an additional speaker on a marginal match.
	if best >= 0.55 {
		return index
	}
	if best >= 0.43 || len(v[id]) >= 8 {
		return 0
	}
	v[id] = append(v[id], sample)
	return len(v[id])
}

func voiceID(id string, voice int) string {
	if voice == 0 {
		return id
	}
	return id + "#" + strconv.Itoa(voice)
}

func voiceLabel(id string, names map[string]string) string {
	mic, number, grouped := strings.Cut(id, "#")
	name := speakerLabel(names[mic])
	if grouped {
		if name != "" {
			name += " · "
		}
		name += "Голос " + number
	}
	return name
}
