// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

type mapiSubjectStore struct {
	*storage.Store
	row storage.MAPIAssociated
}

func (s mapiSubjectStore) MAPIAssociatedItems(context.Context, string, string, uint64) ([]storage.MAPIAssociated, error) {
	return []storage.MAPIAssociated{s.row}, nil
}

func TestMAPIAssociatedSubject(t *testing.T) {
	const settings = "IPM.Configuration.MessageListSettings"
	wide := func(s string) []byte { return mapiUnicode(nil, s) }
	for _, tc := range []struct {
		name   string
		values map[uint32][]byte
		want   []byte
	}{
		{"empty", map[uint32][]byte{}, []byte{1, 1}},
		{"settings", map[uint32][]byte{
			0x001a001f: wide(settings), 0x003d001f: wide(""), 0x0e1d001f: wide(settings),
		}, append([]byte{1, 4}, wide(settings)...)},
		{"explicit-parts", map[uint32][]byte{
			0x003d001f: wide("Re: "), 0x0e1d001f: wide("Я"), 0x0037001f: wide("old"),
		}, []byte{4, 'R', 0, 'e', 0, ':', 0, ' ', 0, 0, 0, 4, 0x2f, 4, 0, 0}},
		{"subject-only", map[uint32][]byte{0x0037001e: {'C', 0xe9, 0}}, []byte{1, 4, 'C', 0, 0xe9, 0, 0, 0}},
		{"prefix-and-subject", map[uint32][]byte{
			0x003d001e: {'P', 0}, 0x0037001f: wide("PX"),
		}, []byte{4, 'P', 0, 0, 0, 4, 'X', 0, 0, 0}},
		{"explicit-empty", map[uint32][]byte{0x0e1d001f: wide(""), 0x0037001f: wide("old")}, []byte{1, 1}},
		{"surrogate-at-limit", map[uint32][]byte{
			0x003d001f: wide("P"), 0x0e1d001f: wide(strings.Repeat("X", 251) + "🙂"),
		}, append([]byte{4, 'P', 0, 0, 0, 4}, wide(strings.Repeat("X", 251))...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.values)
			if err != nil {
				t.Fatal(err)
			}
			b := mapiROPBatch{
				user:    &storage.User{ID: "test"},
				indices: mapiWords(0, mapiUnusedHandle),
				store:   mapiSubjectStore{row: storage.MAPIAssociated{Key: 3, Counter: 2, Values: raw}},
			}
			opened := b.openAssociated(t.Context(), 1, 0, mapiFolder{fid: 7}, 3, 0)
			want := append([]byte{3, 1, 0, 0, 0, 0, 0}, tc.want...)
			want = append(want, 0, 0, 0, 0, 0)
			if !bytes.Equal(opened, want) {
				t.Fatalf("OpenMessage = %x, want %x", opened, want)
			}
			r := mapiReader{data: []byte{0x10, 0, 1, 0, 0}}
			reloaded, status := b.operation(t.Context(), &r, time.Time{}, 1024)
			want[0] = 0x10
			if status != 0 || r.bad || len(r.data) != 0 || !bytes.Equal(reloaded, want) {
				t.Fatalf("ReloadCachedInformation = %x (%x), want %x", reloaded, status, want)
			}
		})
	}
}
