// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/gatewayctl"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/vks"
)

const gatewayAdminPath = "/api/v1/admin/vks/gateways"
const gatewaySyncPath = "/api/v1/vks/gateway/sync"
const gatewayKey = "vks.gateway.catalog.v1"

type gatewayRecord struct {
	Policy gatewayctl.Policy `json:"policy"`
	Digest string            `json:"digest,omitempty"`
	Last   time.Time         `json:"last_seen"`
	Status string            `json:"status"`
	Calls  []gatewayctl.Call `json:"calls,omitempty"`
}
type gatewayCatalog map[string]*gatewayRecord

func gatewayFail(w http.ResponseWriter, status int) {
	writeJSON(w, status, map[string]string{"error": http.StatusText(status)})
}

// Compare the previous serialized state in the database, including in a
// multi-coordinator deployment. Only the winner receives a dial command.
func (s *Server) gatewayUpdate(w http.ResponseWriter, r *http.Request, fn func(gatewayCatalog) (any, int, bool)) {
	ctx := r.Context()
	for i := 0; i < 6; i++ {
		raw, ok, err := s.store.GetSetting(ctx, gatewayKey)
		c := gatewayCatalog{}
		if err != nil || ok && (json.Unmarshal([]byte(raw), &c) != nil || c == nil) {
			break
		}
		result, status, write := fn(c)
		if status >= 400 {
			gatewayFail(w, status)
			return
		}
		if write {
			data, e := json.Marshal(c)
			if e != nil || len(data) > 2<<20 {
				gatewayFail(w, 413)
				return
			}
			if !ok {
				ok, err = s.store.PutSettingIfAbsent(ctx, gatewayKey, string(data))
			} else {
				ok, err = s.swapGateways(ctx, raw, string(data))
			}
			if err != nil {
				break
			}
			if !ok {
				continue
			}
		}
		writeJSON(w, status, result)
		return
	}
	gatewayFail(w, 503)
}
func (s *Server) swapGateways(ctx context.Context, old, next string) (bool, error) {
	res, err := s.store.DB().ExecContext(ctx, "UPDATE settings SET value=$1, updated_at=$2 WHERE key=$3 AND value=$4", next, time.Now().UTC(), gatewayKey, old)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
func gatewayDigest(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}
func (s *Server) handleGatewayAdmin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	admin, ok := s.requireGlobalAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		Policy gatewayctl.Policy `json:"policy"`
		Rotate bool              `json:"rotate"`
		Delete bool              `json:"delete"`
	}
	if r.Method != http.MethodGet {
		if r.Method != http.MethodPut {
			gatewayFail(w, 405)
			return
		}
		if decodeMeetingRequest(w, r, &req, 128<<10) != nil || !gatewayctl.ID.MatchString(req.Policy.ID) {
			gatewayFail(w, 400)
			return
		}
	}
	var prepared *gatewayctl.Policy
	s.gatewayUpdate(w, r, func(c gatewayCatalog) (any, int, bool) {
		if r.Method == http.MethodGet {
			rows := []gatewayRecord{}
			for _, rec := range c {
				row := *rec
				row.Digest = ""
				row.Calls = nil
				for i := range row.Policy.Routes {
					row.Policy.Routes[i].Hash = ""
				}
				if time.Since(rec.Last) > 15*time.Second {
					row.Status = "offline"
				}
				rows = append(rows, row)
			}
			return map[string]any{"gateways": rows}, 200, false
		}
		in := req.Policy
		old := c[in.ID]
		if old == nil {
			if in.Revision != 0 || req.Delete || len(c) >= 64 {
				return nil, 409, false
			}
			old = &gatewayRecord{}
		}
		if old.Policy.Revision != in.Revision {
			return nil, 409, false
		}
		if req.Delete {
			delete(c, in.ID)
			s.log.Info("gateway removed", "id", in.ID, "admin", admin.ID)
			return map[string]bool{"deleted": true}, 200, true
		}
		if prepared == nil {
			if in.Prepare(old.Policy) != nil {
				return nil, 400, false
			}
			for _, line := range in.Routes {
				m, e := (vks.Meetings{Store: s.store}).Get(r.Context(), line.Room)
				if e != nil || m.Room != line.Room || m.Backend() != vks.ProviderSFU || m.Webinar || m.IsCalendar() {
					return nil, 422, false
				}
			}
			prepared = &in
		}
		p := *prepared
		p.Revision++
		secret := ""
		digest := old.Digest
		if req.Rotate || digest == "" {
			secret = rand.Text() + rand.Text()
			digest = gatewayDigest(secret)
		}
		c[p.ID] = &gatewayRecord{Policy: p, Digest: digest, Status: "offline"}
		s.log.Info("gateway policy update", "id", p.ID, "revision", p.Revision, "admin", admin.ID)
		return map[string]any{"revision": p.Revision, "key": secret}, 200, true
	})
}

func (s *Server) handleGatewaySync(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		gatewayFail(w, 405)
		return
	}
	var request gatewayctl.Sync
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Gateway ")
	if len(key) != 52 || !strings.HasPrefix(r.Header.Get("Authorization"), "Gateway ") || decodeMeetingRequest(w, r, &request, 64<<10) != nil || len(request.Calls) > 64 {
		gatewayFail(w, 401)
		return
	}
	s.gatewayUpdate(w, r, func(c gatewayCatalog) (any, int, bool) {
		rec := c[request.ID]
		if rec == nil || subtle.ConstantTimeCompare([]byte(rec.Digest), []byte(gatewayDigest(key))) != 1 {
			return nil, 401, false
		}
		out := gatewayctl.Reply{Policy: rec.Policy}
		now := time.Now().UTC()
		state := "applying"
		if request.Revision == rec.Policy.Revision && (request.Status == "ready" || request.Status == "error" || request.Status == "disabled") {
			state = request.Status
		}
		changed := state != rec.Status || now.Sub(rec.Last) >= 5*time.Second
		if changed {
			rec.Last = now
			rec.Status = state
		}
		for _, report := range request.Calls {
			found := false
			for i, x := range rec.Calls {
				if report.ID != x.ID {
					continue
				}
				found = true
				if x.State == "stopping" || x.State == "failed" || x.State == "ended" || !rec.Policy.Enabled {
					out.Stop = append(out.Stop, x.ID)
				}
				if x.State == "connected" && report.State == "connected" && now.Sub(x.Updated) >= 6*time.Second {
					rec.Calls[i].Updated = now
					changed = true
				}
				if report.State == "failed" || report.State == "ended" || report.State == "connected" && x.State == "calling" {
					if x.State != report.State {
						rec.Calls[i].State = report.State
						rec.Calls[i].Updated = now
						changed = true
					}
				}
			}
			if !found {
				out.Stop = append(out.Stop, report.ID)
			}
		}
		for i, x := range rec.Calls {
			if x.State == "queued" && now.Sub(x.Created) < 15*time.Second && state == "ready" && rec.Policy.Enabled {
				rec.Calls[i].State = "calling"
				rec.Calls[i].Updated = now
				out.Start = append(out.Start, x)
				changed = true
			} else if x.State == "queued" && now.Sub(x.Created) >= 15*time.Second ||
				x.State == "calling" && now.Sub(x.Updated) > 65*time.Second ||
				x.State == "connected" && now.Sub(x.Updated) > 20*time.Second ||
				x.State == "stopping" && now.Sub(x.Updated) > 20*time.Second {
				rec.Calls[i].State = "failed"
				rec.Calls[i].Updated = now
				changed = true
			}
		}
		return out, 200, changed
	})
}
func (s *Server) gatewayDial(w http.ResponseWriter, r *http.Request, account meetings.Account, room, session string) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.meetings.CanDial(account, room, session) {
		writeMeetingError(w, meetings.ErrNotFound)
		return
	}
	var req struct {
		Action  string `json:"action"`
		Gateway string `json:"gateway"`
		Number  string `json:"number"`
		Target  string `json:"target"`
		ID      string `json:"id"`
	}
	if decodeMeetingRequest(w, r, &req, 1024) != nil {
		gatewayFail(w, 400)
		return
	}
	id := "tms-" + strings.ReplaceAll(room, "-", "")
	type option struct {
		Gateway  string            `json:"gateway"`
		Name     string            `json:"name"`
		Number   string            `json:"number"`
		Protocol string            `json:"protocol"`
		Targets  []string          `json:"targets"`
		Online   bool              `json:"online"`
		Calls    []gatewayctl.Call `json:"calls"`
	}
	s.gatewayUpdate(w, r, func(c gatewayCatalog) (any, int, bool) {
		options := []option{}
		now := time.Now().UTC()
		for k, g := range c {
			if !g.Policy.Enabled {
				continue
			}
			for _, line := range g.Policy.Routes {
				if !line.Enabled || line.Room != id || len(line.Targets) == 0 {
					continue
				}
				online := now.Sub(g.Last) < 15*time.Second && g.Status == "ready"
				opt := option{k, g.Policy.Name, line.Number, g.Policy.Protocol, line.Targets, online, nil}
				for _, x := range g.Calls {
					if x.Number == line.Number && ((x.State != "ended" && x.State != "failed") || now.Sub(x.Updated) < 30*time.Second) {
						opt.Calls = append(opt.Calls, x)
					}
				}
				options = append(options, opt)
				if req.Gateway != k || req.Number != line.Number {
					continue
				}
				if req.Action == "stop" {
					for i, x := range g.Calls {
						if x.ID == req.ID && x.Number == line.Number && x.State != "ended" && x.State != "failed" {
							state := "stopping"
							if x.State == "queued" {
								state = "ended"
							}
							g.Calls[i].State = state
							g.Calls[i].Updated = now
							return g.Calls[i], 200, true
						}
					}
				}
				if req.Action != "dial" || !slices.Contains(line.Targets, req.Target) {
					continue
				}
				if !online {
					return nil, 503, false
				}
				g.Calls = slices.DeleteFunc(g.Calls, func(x gatewayctl.Call) bool {
					return (x.State == "ended" || x.State == "failed") && now.Sub(x.Updated) > 30*time.Second
				})
				for _, x := range g.Calls {
					if x.Number == line.Number && ((x.State != "failed" && x.State != "ended") || now.Sub(x.Created) < 3*time.Second) {
						return nil, 409, false
					}
				}
				// Recent hangups remain visible in the UI when there is room.
				// Do not charge a released line against the live capacity.
				if len(g.Calls) >= gatewayctl.MaxDialCalls {
					i := slices.IndexFunc(g.Calls, func(x gatewayctl.Call) bool {
						return (x.State == "ended" || x.State == "failed") && now.Sub(x.Created) >= 3*time.Second
					})
					if i < 0 {
						return nil, 429, false
					}
					g.Calls = slices.Delete(g.Calls, i, i+1)
				}
				call := gatewayctl.Call{ID: uuid.NewString(), Number: line.Number, Target: req.Target, Created: now, Updated: now, State: "queued"}
				g.Calls = append(g.Calls, call)
				return call, 202, true
			}
		}
		if req.Action == "list" {
			return map[string]any{"options": options}, 200, false
		}
		return nil, 404, false
	})
}
