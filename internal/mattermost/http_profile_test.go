//go:build tmsprofile

package mattermost

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPProfilePreservesJSONAndBypassesStreams(t *testing.T) {
	for _, v := range []any{map[string]any{"message": "Привет <>&\n\u2028\xff"}, []any{}, nil, map[string]any{"bad": math.NaN()}} {
		before := httptest.NewRecorder()
		before.Header().Set("Content-Type", "application/json")
		before.WriteHeader(201)
		_ = json.NewEncoder(before).Encode(v)
		after := httptest.NewRecorder()
		w := profileHTTPWriter(after, "/users/me")
		for _, stage := range httpProfileStageNames[:5] {
			profileHTTPStage(w, stage)
		}
		write(w, 201, v)
		if after.Code != before.Code || after.Body.String() != before.Body.String() || after.Header().Get("Content-Type") != before.Header().Get("Content-Type") {
			t.Fatal("profiling changed JSON response")
		}
		for _, stage := range httpProfileStageNames {
			if !strings.Contains(after.Header().Get("Server-Timing"), stage+";dur=") {
				t.Fatal("missing stage", stage)
			}
		}
	}
	for _, path := range []string{"/websocket", "/files/1", "/tms/agents/1", "/plugins/x", "/commands/execute"} {
		original := httptest.NewRecorder()
		if got := profileHTTPWriter(original, path); got != original {
			t.Fatal("stream/external handler wrapped", path)
		}
	}
}
