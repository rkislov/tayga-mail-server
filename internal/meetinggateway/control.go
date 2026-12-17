// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/emiago/sipgo"
	"github.com/tayga/tms/internal/gatewayctl"
)

// The management API cannot change the local SIP peer, secret files,
// executable paths, trusted terminal addresses or bind interfaces.
type Control struct {
	ID       string    `json:"id"`
	KeyFile  string    `json:"key_file"`
	Protocol string    `json:"protocol"`
	GK       *GKConfig `json:"gnugk,omitempty"`
}

func (c *Control) validate() error {
	if c == nil {
		return nil
	}
	if !gatewayctl.ID.MatchString(c.ID) || !filepath.IsAbs(c.KeyFile) || (c.Protocol != "sip" && c.Protocol != "h323") {
		return errors.New("invalid gateway control identity")
	}
	if g := c.GK; g != nil {
		st, e := os.Stat(g.Binary)
		if c.Protocol != "h323" || !filepath.IsAbs(g.Binary) || e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 || len(g.Terminals) == 0 {
			return errors.New("invalid local gatekeeper")
		}
		for _, host := range append([]string{g.Bind, g.Signal}, g.Terminals...) {
			ip, e := netip.ParseAddr(host)
			if e != nil || !ip.Is4() || (!ip.IsPrivate() && !ip.IsLoopback()) {
				return errors.New("gatekeeper needs private IPv4 addresses")
			}
		}
	}
	return nil
}

type runningCall struct {
	call   gatewayctl.Call
	cancel context.CancelFunc
}
type controller struct {
	Control
	mu     sync.Mutex
	policy gatewayctl.Policy
	status string
	last   time.Time
	calls  map[string]*runningCall
	gk     gatekeeper
}

func (c *controller) current() gatewayctl.Policy {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.last) > 15*time.Second || c.status != "ready" {
		return gatewayctl.Policy{}
	}
	return c.policy
}
func (s *Server) line(number string) (Route, bool) {
	line, ok := s.routes[number]
	if !ok || s.control == nil {
		return line, ok
	}
	p := s.control.current()
	r, ok := p.Find(number)
	if !p.Enabled || !ok || !r.Enabled {
		return Route{}, false
	}
	line.Room = r.Room
	line.Video = line.Video && r.Video
	return line, true
}
func (s *Server) reserve(r Route) (Route, func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pool := s.spare[r.Number]
	if len(pool) == 0 {
		return Route{}, nil, false
	}
	line := pool[len(pool)-1]
	s.spare[r.Number] = pool[:len(pool)-1]
	s.busy[r.Number] = len(pool) == 1
	release := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.spare[r.Number] = append(s.spare[r.Number], line)
		delete(s.busy, r.Number)
	}
	active := line
	active.Room = r.Room
	active.Video = r.Video
	return active, release, true
}
func (s *Server) runControl(ctx context.Context, client *sipgo.Client) {
	c := s.control
	defer s.active.Done()
	defer c.gk.close()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		c.mu.Lock()
		req := gatewayctl.Sync{ID: c.ID, Revision: c.policy.Revision, Status: c.status}
		for _, rc := range c.calls {
			req.Calls = append(req.Calls, rc.call)
		}
		c.mu.Unlock()
		reply, err := s.syncControl(ctx, req)
		if err == nil {
			s.applyControl(ctx, client, req, reply)
		} else if time.Since(c.last) > 15*time.Second || errors.Is(err, errControl) {
			c.mu.Lock()
			c.status = "error"
			c.last = time.Time{}
			for _, rc := range c.calls {
				rc.cancel()
			}
			c.mu.Unlock()
			c.gk.close()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

var errControl = errors.New("invalid gateway authorization or policy")

func (s *Server) syncControl(parent context.Context, request gatewayctl.Sync) (gatewayctl.Reply, error) {
	var out gatewayctl.Reply
	key, err := (Route{TokenFile: s.control.KeyFile}).token()
	if err != nil {
		return out, errControl
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	body, _ := json.Marshal(request)
	req, err := http.NewRequestWithContext(ctx, "POST", s.origin+"/api/v1/vks/gateway/sync", bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Gateway "+key)
	req.Header.Set("Content-Type", "application/json")
	res, err := s.http.Do(req)
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 500 {
		return out, errors.New("gateway catalog unavailable")
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 512<<10)).Decode(&out) != nil || out.Policy.ID != request.ID || out.Policy.Protocol != s.control.Protocol || !out.Policy.Valid() {
		return out, errControl
	}
	return out, nil
}
func (s *Server) applyControl(ctx context.Context, client *sipgo.Client, sent gatewayctl.Sync, reply gatewayctl.Reply) {
	c := s.control
	p := reply.Policy
	status := "ready"
	if !p.Enabled {
		status = "disabled"
	}
	for _, line := range p.Routes {
		if line.Enabled && p.Enabled {
			if base, ok := s.routes[line.Number]; !ok || line.Video && !base.Video ||
				c.Protocol == "h323" && len(line.Targets) > 0 && !s.canTranscode() {
				status = "error"
			}
		}
	}
	if status == "ready" && p.Gatekeeper {
		if c.GK == nil || !c.gk.ensure(ctx, c.GK, p) {
			status = "error"
		}
	} else {
		c.gk.close()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, report := range sent.Calls {
		if report.State == "ended" || report.State == "failed" {
			delete(c.calls, report.ID)
		}
	}
	for id, rc := range c.calls {
		if p.Revision != c.policy.Revision || status != "ready" || slices.Contains(reply.Stop, id) {
			rc.cancel()
		}
	}
	c.last = time.Now()
	c.policy = p
	c.status = status
	if status != "ready" {
		return
	}
	for _, call := range reply.Start {
		r, ok := p.Find(call.Number)
		if _, dup := c.calls[call.ID]; dup || !ok || !r.Enabled || !slices.Contains(r.Targets, call.Target) || len(c.calls) >= gatewayctl.MaxDialCalls {
			continue
		}
		callCtx, cancel := context.WithCancel(ctx)
		call.State = "calling"
		c.calls[call.ID] = &runningCall{call, cancel}
		s.active.Add(1)
		go func() {
			defer s.active.Done()
			defer cancel()
			set := func(state string) {
				c.mu.Lock()
				defer c.mu.Unlock()
				if rc := c.calls[call.ID]; rc != nil {
					rc.call.State = state
				}
			}
			if err := s.outgoing(callCtx, client, call, func() { set("connected") }); err != nil && callCtx.Err() == nil {
				set("failed")
			} else {
				set("ended")
			}
		}()
	}
}
