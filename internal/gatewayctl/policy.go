// SPDX-License-Identifier: Apache-2.0
// Package gatewayctl defines the wire contract between the meeting catalog
// and private trunk agents. No SIP destination is chosen by a web client.
package gatewayctl

import (
	"errors"
	"golang.org/x/crypto/bcrypt"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

type Policy struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Protocol   string     `json:"protocol"`
	Enabled    bool       `json:"enabled"`
	Revision   int64      `json:"revision"`
	Entry      string     `json:"entry,omitempty"`
	Routes     []Route    `json:"routes"`
	Neighbors  []Neighbor `json:"neighbors"`
	Gatekeeper bool       `json:"gatekeeper"`
}
type Route struct {
	Number    string   `json:"number"`
	Room      string   `json:"room"`
	Enabled   bool     `json:"enabled"`
	Video     bool     `json:"video"`
	Protected bool     `json:"protected"`
	PIN       string   `json:"pin,omitempty"`
	Hash      string   `json:"pin_hash,omitempty"`
	Targets   []string `json:"targets"`
}
type Neighbor struct {
	ID     string `json:"id"`
	Host   string `json:"host"`
	Send   string `json:"send"`
	Accept string `json:"accept"`
}
type Call struct {
	ID      string    `json:"id"`
	Number  string    `json:"number"`
	Target  string    `json:"target"`
	State   string    `json:"state"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
}
type Sync struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Status   string `json:"status"`
	Calls    []Call `json:"calls"`
}
type Reply struct {
	Policy Policy   `json:"policy"`
	Start  []Call   `json:"start,omitempty"`
	Stop   []string `json:"stop,omitempty"`
}

// MaxDialCalls is shared by the coordinator and the local agent.
const MaxDialCalls = 50

var (
	ID     = regexp.MustCompile("^[A-Za-z][A-Za-z0-9_-]{0,31}$")
	Digits = regexp.MustCompile("^[0-9]{1,15}$")
	pin    = regexp.MustCompile("^[0-9]{4,12}$")
	room   = regexp.MustCompile("^tms-[a-f0-9]{32}$")
	// An exact user@domain, with no URI parameters, headers or dial plan escapes.
	target    = regexp.MustCompile("^[a-zA-Z0-9+_.-]{1,64}@[a-zA-Z0-9][a-zA-Z0-9.-]{0,126}$")
	ErrPolicy = errors.New("invalid gateway policy")
)

func (p Policy) Find(n string) (Route, bool) {
	for _, r := range p.Routes {
		if n == r.Number {
			return r, true
		}
	}
	return Route{}, false
}
func (p Policy) Valid() bool {
	if !ID.MatchString(p.ID) || len(p.Name) > 120 || strings.TrimSpace(p.Name) == "" || p.Protocol != "sip" && p.Protocol != "h323" || len(p.Routes) > 460 || len(p.Neighbors) > 32 {
		return false
	}
	if p.Protocol != "h323" && (p.Gatekeeper || len(p.Neighbors) > 0) || p.Protocol != "sip" && p.Entry != "" || p.Entry != "" && !Digits.MatchString(p.Entry) {
		return false
	}
	seen := map[string]bool{}
	for _, r := range p.Routes {
		if !Digits.MatchString(r.Number) || seen[r.Number] || r.Number == p.Entry || !room.MatchString(r.Room) || r.PIN != "" || r.Protected != (r.Hash != "") || r.Protected && p.Entry == "" || len(r.Targets) > MaxDialCalls || p.Protocol == "h323" && !r.Video && len(r.Targets) > 0 {
			return false
		}
		if r.Protected {
			cost, e := bcrypt.Cost([]byte(r.Hash))
			if e != nil || cost != bcrypt.DefaultCost {
				return false
			}
		}
		seen[r.Number] = true
		targets := map[string]bool{}
		for _, v := range r.Targets {
			if !target.MatchString(v) || targets[v] || strings.Contains(v, "..") {
				return false
			}
			if p.Protocol == "h323" {
				number, host, _ := strings.Cut(v, "@")
				ip, err := netip.ParseAddr(host)
				if !Digits.MatchString(number) || err != nil || !ip.Is4() || (!ip.IsPrivate() && !ip.IsLoopback()) {
					return false
				}
			}
			targets[v] = true
		}
	}
	names := map[string]bool{strings.ToLower(p.ID): true}
	for _, n := range p.Neighbors {
		a, e := netip.ParseAddr(n.Host)
		if e != nil || !a.Is4() || (!a.IsPrivate() && !a.IsLoopback()) || !ID.MatchString(n.ID) || names[strings.ToLower(n.ID)] || !Digits.MatchString(n.Send) || !Digits.MatchString(n.Accept) {
			return false
		}
		names[strings.ToLower(n.ID)] = true
	}
	return true
}

// Prepare ignores supplied verifiers. A blank replacement keeps a PIN only
// for the same gateway, extension and room. Moving a route requires a new PIN.
func (p *Policy) Prepare(old Policy) error {
	if len(p.Routes) > 460 {
		return ErrPolicy
	}
	for i := range p.Routes {
		r := &p.Routes[i]
		r.Hash = ""
		if !r.Protected {
			if r.PIN != "" {
				return ErrPolicy
			}
			continue
		}
		prev, ok := old.Find(r.Number)
		if r.PIN == "" && ok && old.ID == p.ID && prev.Room == r.Room && prev.Protected {
			r.Hash = prev.Hash
			continue
		}
		if !pin.MatchString(r.PIN) {
			return ErrPolicy
		}
		h, e := bcrypt.GenerateFromPassword([]byte(r.PIN), bcrypt.DefaultCost)
		if e != nil {
			return e
		}
		r.Hash = string(h)
		r.PIN = ""
	}
	if !p.Valid() {
		return ErrPolicy
	}
	return nil
}
