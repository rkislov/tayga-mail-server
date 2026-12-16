// SPDX-License-Identifier: Apache-2.0
package meetingmedia

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestGenerationClientRequiresMatchingAcknowledgement(t *testing.T) {
	boot, room, peer := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, tc := range []struct {
		name   string
		status int
		echo   string
	}{
		{"legacy", 404, ""},
		{"empty success", 204, ""},
		{"other generation", 204, "generation"},
		{"other process", 204, "boot"},
		{"duplicate", 204, "duplicate"},
		{"precondition failed", 412, ""},
		{"old server unavailable", 503, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "PUT" || r.URL.Path != Path+room+"/generation" || r.Header.Get(GenerationHeader) != "7" || r.Header.Get(IncarnationHeader) != boot {
					t.Error("unexpected request before a successful barrier")
				}
				if tc.echo != "" {
					w.Header().Set(GenerationHeader, "7")
					w.Header().Set(IncarnationHeader, boot)
				}
				switch tc.echo {
				case "generation":
					w.Header().Set(GenerationHeader, "6")
				case "boot":
					w.Header().Set(IncarnationHeader, uuid.NewString())
				case "duplicate":
					w.Header().Add(GenerationHeader, "7")
				}
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			c := Client{Origin: server.URL, HTTP: server.Client(), Generation: 7, Incarnation: boot}
			_, err := c.Connect(t.Context(), room, peer, Offer{SDP: "test"})
			if !errors.Is(err, ErrGeneration) || calls.Load() != 1 {
				t.Fatalf("unacknowledged offer: err=%v requests=%d", err, calls.Load())
			}
		})
	}
}

func TestGenerationClientHealthAndStandalone(t *testing.T) {
	room, id := uuid.NewString(), uuid.NewString()
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get(GenerationHeader) != "" || r.Header.Get(IncarnationHeader) != "" {
			t.Error("unexpected generation on health check or standalone command")
		}
		if r.URL.Path == "/healthz" {
			_, _ = w.Write([]byte(`{"ready":true}`))
			return
		}
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/peers/"+id) {
			t.Error("unexpected standalone request")
		}
		_, _ = w.Write([]byte(`{"sdp":"answer"}`))
	}))
	defer server.Close()
	c := Client{Origin: server.URL, HTTP: server.Client()}
	if answer, err := c.Connect(t.Context(), room, id, Offer{}); err != nil || answer != "answer" {
		t.Fatalf("standalone: %s %v", answer, err)
	}
	c.Generation = 9
	if err := c.Advance(t.Context(), room); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	c.Incarnation = uuid.NewString()
	if h, err := c.Health(t.Context()); err != nil || !h.Ready || calls.Load() != 2 {
		t.Fatalf("health: %+v %v", h, err)
	}
}
