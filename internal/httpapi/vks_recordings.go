// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/vks"
)

const recordingsPrefix = "/api/v1/vks/recordings/"
const archiveCookie = "__Secure-tayga-archive"

// Browsers without a streaming file picker use a native attachment download.
// The signed capability is specific to one absolute path, contains no bearer
// token, expires in a minute and works across frontends. Re-check the account,
// owner, tenant, meeting access and policy on the GET as well as on issuance.
func archiveMAC(secret, path, claims string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte("tayga/archive/v1\x00" + path + "\x00" + claims))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}
func archiveGrant(secret, path, uid string, now time.Time) *http.Cookie {
	c := &http.Cookie{Name: archiveCookie, Path: path, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1}
	if uid != "" {
		claims := base64.RawURLEncoding.EncodeToString([]byte(uid)) + "." + strconv.FormatInt(now.Add(time.Minute).Unix(), 10)
		c.Value = claims + "." + archiveMAC(secret, path, claims)
		c.MaxAge = 60
	}
	return c
}
func archivePrincipal(secret, path, value string, now time.Time) string {
	if len(value) > 1024 {
		return ""
	}
	fields := strings.Split(value, ".")
	if len(fields) != 3 || !hmac.Equal([]byte(fields[2]), []byte(archiveMAC(secret, path, fields[0]+"."+fields[1]))) {
		return ""
	}
	exp, e := strconv.ParseInt(fields[1], 10, 64)
	if e != nil || exp <= now.Unix() || exp > now.Add(time.Minute).Unix() {
		return ""
	}
	uid, e := base64.RawURLEncoding.DecodeString(fields[0])
	if e != nil {
		return ""
	}
	return string(uid)
}

// Serve archives outside the state-command transaction. A large response must
// not hold a coordinator lease, a cluster lock or an in-memory command buffer.
func (s *Server) handleMeetingArchive(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	p := strings.Split(strings.TrimPrefix(r.URL.Path, recordingsPrefix), "/")
	room, valid := calendarMeetingID(p[0])
	ticket := len(p) == 4 && p[3] == "ticket" && r.Method == http.MethodPost
	file := len(p) == 3 && (r.Method == http.MethodGet || r.Method == http.MethodHead)
	list := len(p) == 1 && r.Method == http.MethodGet
	if !valid || r.URL.EscapedPath() != r.URL.Path || !list && !file && !ticket || !list && (!meetingmedia.ArchiveID(p[1]) || !meetingmedia.ArchiveFileName(p[2])) {
		http.NotFound(w, r)
		return
	}
	cfg := s.cfgLive().Meetings
	if !cfg.Recording || len(cfg.Nodes) == 0 {
		http.NotFound(w, r)
		return
	}
	secret := os.Getenv(cfg.MediaTokenEnv)
	if len(secret) < 32 || len(secret) > 256 || cfg.Validate() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	uid := ""
	if file && r.Header.Get("Authorization") == "" {
		if cookie, err := r.Cookie(archiveCookie); err == nil {
			uid = archivePrincipal(secret, r.URL.Path, cookie.Value, time.Now())
			http.SetCookie(w, archiveGrant(secret, r.URL.Path, "", time.Now()))
		}
	} else if session, err := s.userFromBearer(r); err == nil {
		uid = session.ID
	}
	if uid == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	u, err := s.store.GetUserByID(r.Context(), uid)
	if err != nil || !u.Enabled || u.AuthSource == "resource" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	m, err := (vks.Meetings{Store: s.store}).Get(r.Context(), p[0])
	if err != nil || m.Room != p[0] || m.OwnerID != u.ID || m.TenantID != u.TenantID || s.vksMeetingProvider(r.Context(), m, u) != vks.ProviderSFU {
		http.NotFound(w, r)
		return
	}
	if ticket {
		path := strings.TrimSuffix(r.URL.Path, "/ticket")
		http.SetCookie(w, archiveGrant(secret, path, u.ID, time.Now()))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	client, err := meetingmedia.HTTPClient(cfg.MediaCAFile)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer client.CloseIdleConnections()
	pool := archivePool{client: client, token: secret, scope: meetingmedia.ArchiveScope(m.TenantID, m.OwnerID, room), room: room}
	for _, n := range cfg.Nodes {
		pool.origins = append(pool.origins, n.URL)
	}
	if list {
		pool.index(w, r)
		return
	}
	pool.download(w, r, p[1], p[2])
}

type archivePool struct {
	client             *http.Client
	token, scope, room string
	origins            []string
}

func (a archivePool) request(ctx context.Context, origin, method, suffix, span string) (*http.Response, error) {
	r, e := http.NewRequestWithContext(ctx, method, origin+meetingmedia.Path+a.room+"/recordings"+suffix, nil)
	if e != nil {
		return nil, e
	}
	r.Header.Set("Authorization", "Bearer "+a.token)
	r.Header.Set(meetingmedia.ArchiveScopeHeader, a.scope)
	r.Header.Set("Accept-Encoding", "identity")
	if span != "" {
		r.Header.Set("Range", span)
	}
	return a.client.Do(r)
}

func (a archivePool) index(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[string]int{}
	conflicts := map[string]bool{}
	result := meetingmedia.ArchiveList{Recordings: []meetingmedia.ArchivePart{}}
	good := 0
	for _, origin := range a.origins {
		wg.Go(func() {
			resp, err := a.request(ctx, origin, http.MethodGet, "", "")
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return
			}
			var node meetingmedia.ArchiveList
			if json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&node) != nil || node.Recordings == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			good++
			result.Partial = result.Partial || node.Partial
			for _, p := range node.Recordings {
				if !p.Valid() {
					result.Partial = true
					continue
				}
				if i, exists := seen[p.ID]; exists {
					old := &result.Recordings[i]
					if old.Salvaged != p.Salvaged {
						if old.Salvaged {
							*old = p
							delete(conflicts, p.ID)
						}
						continue
					}
					if old.GroupID != p.GroupID || old.Part != p.Part || !old.Started.Equal(p.Started) || old.DurationMS != p.DurationMS || !slices.Equal(old.Files, p.Files) {
						conflicts[p.ID] = true
						result.Partial = true
					} else if p.Replica == "verified" || old.Replica == "" {
						old.Replica = p.Replica
					}
					continue
				}
				if len(result.Recordings) >= meetingmedia.MaxArchiveParts {
					result.Partial = true
					continue
				}
				seen[p.ID] = len(result.Recordings)
				result.Recordings = append(result.Recordings, p)
			}
		})
	}
	wg.Wait()
	if good == 0 {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	result.Partial = result.Partial || good != len(a.origins)
	result.Recordings = slices.DeleteFunc(result.Recordings, func(p meetingmedia.ArchivePart) bool { return conflicts[p.ID] })
	// Keep the two documents visible above potentially hundreds of mic files.
	primaryFiles := []string{"conference.mp4", "minutes.txt", "transcript.txt", "screen.mp4", "mix.m4a", "mix.wav"}
	rank := func(name string) int {
		if i := slices.Index(primaryFiles, name); i >= 0 {
			return i
		}
		return len(primaryFiles)
	}
	for _, p := range result.Recordings {
		slices.SortStableFunc(p.Files, func(x, y meetingmedia.ArchiveFile) int { return rank(x.Name) - rank(y.Name) })
		if _, exists := seen[p.GroupID]; !exists {
			result.Partial = true
		}
	}
	slices.SortFunc(result.Recordings, func(x, y meetingmedia.ArchivePart) int {
		if score := y.Started.Compare(x.Started); score != 0 {
			return score
		}
		return strings.Compare(x.ID, y.ID)
	})
	writeJSON(w, http.StatusOK, result)
}

type archiveLocation struct {
	salvaged       bool
	origin, digest string
	size           int64
}

// Probe every configured origin once. A duplicate ID must identify the
// same bytes before allowing range requests to switch between sites.
func (a archivePool) locate(parent context.Context, suffix string) ([]archiveLocation, int) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	replies := make([]archiveLocation, len(a.origins))
	var wg sync.WaitGroup
	for i, origin := range a.origins {
		wg.Go(func() {
			resp, err := a.request(ctx, origin, http.MethodHead, suffix, "")
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK && resp.ContentLength > 0 {
				replies[i] = archiveLocation{origin: origin, digest: resp.Header.Get(meetingmedia.ArchiveDigestHeader), size: resp.ContentLength, salvaged: resp.Header.Get(meetingmedia.ArchiveRecoveryHeader) == "1"}
			} else if resp.StatusCode == http.StatusNotFound {
				replies[i].size = -1
			}
		})
	}
	wg.Wait()
	status := http.StatusNotFound
	var size int64
	var digest string
	// A salvaged prefix is a fallback, never a byte-identical copy.
	primary := slices.ContainsFunc(replies, func(p archiveLocation) bool { return p.size > 0 && !p.salvaged })
	var choices []archiveLocation
	for _, p := range replies {
		if p.size < 0 || primary && p.salvaged {
			continue
		}
		if p.size == 0 {
			status = http.StatusServiceUnavailable
			continue
		}
		if size != 0 && size != p.size || digest != "" && p.digest != "" && digest != p.digest {
			return nil, http.StatusConflict
		}
		size = p.size
		if p.digest != "" {
			digest = p.digest
		}
		choices = append(choices, p)
	}
	if len(choices) == 0 {
		return nil, status
	}
	return choices, http.StatusOK
}

func (a archivePool) download(w http.ResponseWriter, r *http.Request, id, name string) {
	span := r.Header.Get("Range")
	if len(r.Header.Values("Range")) > 1 || len(span) > 64 || strings.Contains(span, ",") {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	suffix := "/" + id + "/" + name
	choices, code := a.locate(r.Context(), suffix)
	if code != http.StatusOK {
		w.WriteHeader(code)
		return
	}
	// The first node can disappear between the parallel HEAD probes and
	// the actual GET. Retry another replica before committing any bytes.
	var resp *http.Response
	for _, p := range choices {
		candidate, err := a.request(r.Context(), p.origin, r.Method, suffix, span)
		if err != nil {
			continue
		}
		cr := candidate.Header.Get("Content-Range")
		valid := candidate.StatusCode == http.StatusOK && candidate.ContentLength == p.size ||
			candidate.StatusCode == http.StatusPartialContent && span != "" && strings.HasSuffix(cr, "/"+strconv.FormatInt(p.size, 10))
		if valid && (candidate.Header.Get(meetingmedia.ArchiveRecoveryHeader) == "1") == p.salvaged && (p.digest == "" || p.digest == candidate.Header.Get(meetingmedia.ArchiveDigestHeader)) || candidate.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			resp = candidate
			break
		}
		candidate.Body.Close()
	}
	if resp == nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent:
		if resp.ContentLength <= 0 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
	case http.StatusNotFound, http.StatusRequestedRangeNotSatisfiable:
		if cr := resp.Header.Get("Content-Range"); cr != "" {
			w.Header().Set("Content-Range", cr)
		}
		w.WriteHeader(resp.StatusCode)
		return
	default:
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		h.Set("Content-Range", cr)
	}
	h.Set("Content-Disposition", "attachment; filename=\""+id+"-"+name+"\"")
	h.Set("Content-Type", meetingmedia.ArchiveContentType(name))
	h.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodGet {
		if _, err := io.CopyN(w, resp.Body, resp.ContentLength); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}
