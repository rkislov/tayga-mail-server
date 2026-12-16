// SPDX-License-Identifier: Apache-2.0
package meetingmedia

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestInventoryValidateReply(t *testing.T) {
	boot, room := uuid.NewString(), uuid.NewString()
	id := uuid.NewString()
	peer := func(id string, slot int) string { return fmt.Sprintf(`{"id":%q,"slot":%d,"ready":true}`, id, slot) }
	wrap := func(values ...string) string { return `{"peers":[` + strings.Join(values, ",") + `]}` }
	for _, tc := range []struct {
		name, wire string
		want       error
	}{
		{"empty", wrap(), nil},
		{"listeners", wrap(peer(id, -1), peer(uuid.NewString(), -1)), nil},
		{"bad session", wrap(peer("bad", 0)), ErrUnavailable},
		{"slot", wrap(peer(id, MaxStageSize)), ErrUnavailable},
		{"last publisher", wrap(peer(id, MaxStageSize-1)), nil},
		{"duplicate ID", wrap(peer(id, 1), peer(id, 2)), ErrUnavailable},
		{"duplicate slot", wrap(peer(id, 1), peer(uuid.NewString(), 1)), ErrUnavailable},
		{"missing ready", wrap(fmt.Sprintf(`{"id":%q,"slot":0}`, id)), ErrUnavailable},
		{"missing peers", "{}", ErrUnavailable},
		{"large", wrap() + strings.Repeat(" ", 256<<10), ErrUnavailable},
		{"trailing", wrap() + wrap(), ErrUnavailable},
		{"stale", wrap(), ErrGeneration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != Path+room+"/inventory" {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set(GenerationHeader, "3")
				if tc.name != "stale" {
					w.Header().Set(IncarnationHeader, boot)
				}
				_, _ = io.WriteString(w, tc.wire)
			}))
			defer server.Close()
			c := Client{Origin: server.URL, HTTP: server.Client(), Token: "test", Generation: 3, Incarnation: boot}
			got, err := c.Inventory(t.Context(), room)
			if !errors.Is(err, tc.want) || tc.name == "listeners" && len(got.Peers) != 2 {
				t.Fatalf("got %+v, %v, want %v", got, err, tc.want)
			}
		})
	}
}
