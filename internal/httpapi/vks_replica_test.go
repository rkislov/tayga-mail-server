// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestArchiveReplicaProxy(t *testing.T) {
	id := uuid.NewString()
	room := uuid.NewString()
	scope := meetingmedia.ArchiveScope("tenant", "owner", room)
	stamp := time.Now().UTC()
	var fail, conflict, truncate, salvaged atomic.Bool
	var attempts [2]atomic.Int32
	pool := archivePool{room: room, scope: scope, token: "local-test", client: http.DefaultClient}
	for i := range 2 {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer local-test" || r.Header.Get(meetingmedia.ArchiveScopeHeader) != scope {
				w.WriteHeader(401)
				return
			}
			data := "1234567890"
			if i == 1 && truncate.Load() {
				data = "123"
			}
			if strings.HasSuffix(r.URL.Path, "/recordings") {
				p := meetingmedia.ArchivePart{ID: id, GroupID: id, Started: stamp, DurationMS: 1000, Part: 1, Files: []meetingmedia.ArchiveFile{{Name: "conference.mp4", Size: int64(len(data))}}, Replica: "pending"}
				if i == 1 {
					p.Replica = "verified"
					if salvaged.Load() {
						p.Salvaged = true
						p.Replica = ""
					}
				}
				_ = json.NewEncoder(w).Encode(meetingmedia.ArchiveList{Recordings: []meetingmedia.ArchivePart{p}})
				return
			}
			digest := strings.Repeat("a", 64)
			if i == 1 && conflict.Load() {
				digest = strings.Repeat("b", 64)
			}
			w.Header().Set(meetingmedia.ArchiveDigestHeader, digest)
			if i == 1 && salvaged.Load() {
				w.Header().Set(meetingmedia.ArchiveRecoveryHeader, "1")
			}
			if r.Method == http.MethodGet {
				attempts[i].Add(1)
				if i == 0 && fail.Load() {
					w.WriteHeader(503)
					return
				}
			}
			http.ServeContent(w, r, "mix.m4a", stamp, strings.NewReader(data))
		}))
		defer server.Close()
		pool.origins = append(pool.origins, server.URL)
	}
	list := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		pool.index(w, httptest.NewRequest("GET", "/", nil))
		var v meetingmedia.ArchiveList
		if e := json.Unmarshal(w.Body.Bytes(), &v); e != nil || len(v.Recordings) != want || v.Partial != (want == 0) || want == 1 && v.Recordings[0].Replica != "verified" {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	get := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Range", "bytes=1-3")
		pool.download(w, req, id, "mix.m4a")
		if w.Code != want || want == 206 && (w.Body.String() != "234" || w.Header().Get("Content-Type") != "audio/mp4") {
			t.Fatal(w.Code, w.Body.String(), w.Header())
		}
	}
	list(1)
	fail.Store(true)
	get(206)
	if attempts[0].Load() != 1 || attempts[1].Load() != 1 {
		t.Fatal("did not retry secondary after a successful primary HEAD")
	}
	conflict.Store(true)
	get(409)
	conflict.Store(false)
	truncate.Store(true)
	get(409)
	list(0)
	if attempts[1].Load() != 1 {
		t.Fatal("downloaded conflicting files")
	}
	fail.Store(false)
	salvaged.Store(true)
	truncate.Store(true)
	conflict.Store(true)
	w := httptest.NewRecorder()
	pool.index(w, httptest.NewRequest("GET", "/", nil))
	var entries meetingmedia.ArchiveList
	if json.Unmarshal(w.Body.Bytes(), &entries) != nil || entries.Partial || len(entries.Recordings) != 1 || entries.Recordings[0].Salvaged || entries.Recordings[0].Files[0].Size != 10 {
		t.Fatal("full source did not supersede recovered part", w.Body.String())
	}
	before := attempts[1].Load()
	get(206)
	if attempts[1].Load() != before {
		t.Fatal("served recovered prefix when full source available")
	}
	t.Log("primary supersedes shorter salvaged prefix in index and range download")
	t.Log(fmt.Sprintf("two origins; index deduplicated; HEAD ok + GET 503 => secondary 206; conflicts by digest and length blocked before streaming, attempts %d/%d", attempts[0].Load(), attempts[1].Load()))
}
