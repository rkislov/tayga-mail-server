//go:build darwin || linux

package main

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type profileHTTPDistribution struct {
	Count                       int
	MeanMs, P50ms, P95ms, P99ms float64
}
type profileHTTPRouteSummary struct {
	Client profileHTTPDistribution
	Server map[string]profileHTTPDistribution `json:",omitempty"`
}
type profileHTTPObservations map[string]map[string][]float64

// Caller holds the phase's latency mutex. Labels have bounded cardinality and
// never contain account/channel IDs, tokens or query strings.
func (o profileHTTPObservations) add(method, path string, clientMS float64, timing string) {
	route := "other"
	switch {
	case method == "POST" && path == "/api/v4/posts":
		route = "post"
	case path == "/api/v4/users/me":
		route = "me"
	case strings.Contains(path, "/posts?"):
		route = "history"
	case strings.HasSuffix(path, "/channels"):
		route = "channels"
	}
	if o[route] == nil {
		o[route] = map[string][]float64{}
	}
	o[route]["client"] = append(o[route]["client"], clientMS)
	seen := map[string]bool{}
	for _, part := range strings.Split(timing, ",") {
		pair := strings.SplitN(strings.TrimSpace(part), ";dur=", 2)
		if len(pair) != 2 {
			continue
		}
		name := pair[0]
		switch name {
		case "admission", "auth", "policy", "data", "handler", "json":
		default:
			continue
		}
		value, err := strconv.ParseFloat(pair[1], 64)
		if err != nil || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) || seen[name] {
			continue
		}
		seen[name] = true
		o[route][name] = append(o[route][name], value)
	}
}
func (o profileHTTPObservations) summary() map[string]profileHTTPRouteSummary {
	out := map[string]profileHTTPRouteSummary{}
	distribution := func(values []float64) profileHTTPDistribution {
		sort.Float64s(values)
		var sum float64
		for _, v := range values {
			sum += v
		}
		n := len(values)
		return profileHTTPDistribution{n, sum / float64(n), values[n*50/100], values[n*95/100], values[n*99/100]}
	}
	for route, stages := range o {
		row := profileHTTPRouteSummary{Server: map[string]profileHTTPDistribution{}}
		for name, values := range stages {
			if name == "client" {
				row.Client = distribution(values)
			} else {
				row.Server[name] = distribution(values)
			}
		}
		out[route] = row
	}
	return out
}
func TestProfileHTTPObservationsBoundedAndExact(t *testing.T) {
	o := profileHTTPObservations{}
	o.add("GET", "/api/v4/channels/private-id/posts?token=never-a-label", 20, "auth;dur=3, admission;dur=2, secret-id;dur=99, auth;dur=999, json;dur=NaN")
	o.add("GET", "/api/v4/channels/another-id/posts?per_page=50", 40, "auth;dur=5")
	x := o.summary()
	if len(x) != 1 || x["history"].Client.Count != 2 || x["history"].Client.MeanMs != 30 || x["history"].Server["auth"].MeanMs != 4 || len(x["history"].Server) != 2 {
		t.Fatal(x)
	}
}
