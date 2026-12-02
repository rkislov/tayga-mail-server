//go:build tmsprofile

package mattermost

// Opt-in test binary instrumentation. Never enabled by the release build.
import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

var httpProfileStageNames = [...]string{"admission", "auth", "policy", "data", "handler", "json"}

type httpProfileWriter struct {
	http.ResponseWriter
	last time.Time
	ms   [6]float64
}

func profileHTTPWriter(w http.ResponseWriter, path string) http.ResponseWriter {
	if restLaneBypass(path) {
		return w
	}
	return &httpProfileWriter{ResponseWriter: w, last: time.Now()}
}
func profileHTTPStage(w http.ResponseWriter, name string) {
	p, ok := w.(*httpProfileWriter)
	if !ok {
		return
	}
	for i, s := range httpProfileStageNames {
		if name == s {
			now := time.Now()
			p.ms[i] += float64(now.Sub(p.last)) / 1e6
			p.last = now
			return
		}
	}
}
func writeProfileJSON(w http.ResponseWriter, status int, v any) bool {
	p, ok := w.(*httpProfileWriter)
	if !ok {
		return false
	}
	profileHTTPStage(p, "handler")
	data, err := json.Marshal(v)
	profileHTTPStage(p, "json")
	var timing strings.Builder
	for i, name := range httpProfileStageNames {
		if i > 0 {
			timing.WriteString(", ")
		}
		fmt.Fprintf(&timing, "%s;dur=%.6f", name, p.ms[i])
	}
	p.Header().Set("Server-Timing", timing.String())
	p.Header().Set("Content-Type", "application/json")
	p.ResponseWriter.WriteHeader(status)
	// Encoder.Encode uses Marshal's default escaping and appends a newline.
	// Preserve its empty body on an encoding error as well.
	if err == nil {
		_, _ = p.ResponseWriter.Write(append(data, '\n'))
	}
	return true
}
