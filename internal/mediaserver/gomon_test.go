// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestGomonAdapterRejectsFailure(t *testing.T) {
	var attempted atomic.Bool
	after := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { attempted.Store(true) }))
	defer after.Close()
	for _, tc := range []int{307, 403, 503, 200} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/integrations/tayga/media" || r.Header.Get("Authorization") != "Bearer "+strings.Repeat("x", 40) {
				t.Error("wrong route or service identity")
			}
			w.Header().Set("Location", after.URL)
			w.WriteHeader(tc)
			_, _ = w.Write([]byte(`{"url":"ws://untrusted.example","token":"unsafe"}`))
		}))
		room := &conference{instance: uuid.NewString(), id: uuid.NewString(), gomon: &Gomon{origin: srv.URL, token: strings.Repeat("x", 40)}}
		link, err := room.joinGomon(context.Background(), nil, 0, nil, func() {})
		srv.Close()
		if link != nil || !errors.Is(err, meetingmedia.ErrUnavailable) || attempted.Load() {
			t.Fatal("the adapter must fail closed")
		}
	}
}
func TestGomonAdapterConfig(t *testing.T) {
	for _, raw := range []string{"", "http://example.test", "https://user@host", "https://host/redirect", "https://host?key=test", "https://host#fragment"} {
		t.Setenv("TAYGA_GOMON_MEDIA_URL", raw)
		t.Setenv("TAYGA_GOMON_MEDIA_TOKEN", strings.Repeat("x", 40))
		if _, err := GomonFromEnv(); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
