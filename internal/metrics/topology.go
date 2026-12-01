package metrics

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/topology"
)

type TopologySource interface {
	Mode() string
	Snapshot(context.Context) (topology.Snapshot, error)
}
type deploymentCollector struct{ source TopologySource }

var topologyDescs = []*prometheus.Desc{
	prometheus.NewDesc("tayga_deployment_info", "Deployment mode", []string{"mode"}, nil),
	prometheus.NewDesc("tayga_topology_scrape_success", "1 when topology was read successfully", nil, nil),
	prometheus.NewDesc("tayga_deployment_nodes", "Known server processes by role and state", []string{"role", "state"}, nil),
	prometheus.NewDesc("tayga_node_up", "1 when node liveness is current", []string{"node", "role"}, nil),
	prometheus.NewDesc("tayga_service_state", "Observed service state; TCP checks prove listening, not end-to-end availability", []string{"node", "role", "service", "state"}, nil),
	prometheus.NewDesc("tayga_node_observation_age_seconds", "Age of last runtime report", []string{"node", "role"}, nil),
}

func (c *deploymentCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range topologyDescs {
		ch <- d
	}
}
func (c *deploymentCollector) Collect(ch chan<- prometheus.Metric) {
	ch <- prometheus.MustNewConstMetric(topologyDescs[0], prometheus.GaugeValue, 1, c.source.Mode())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	snap, err := c.source.Snapshot(ctx)
	success := 0.
	if err == nil && snap.Available {
		success = 1
	}
	ch <- prometheus.MustNewConstMetric(topologyDescs[1], prometheus.GaugeValue, success)
	if success == 0 {
		return
	}
	counts := map[[2]string]float64{}
	for _, n := range snap.Nodes {
		counts[[2]string{n.Role, n.State}]++
		up := 0.
		if n.Alive {
			up = 1
		}
		ch <- prometheus.MustNewConstMetric(topologyDescs[3], prometheus.GaugeValue, up, n.ID, n.Role)
		if !n.ObservedAt.IsZero() {
			ch <- prometheus.MustNewConstMetric(topologyDescs[5], prometheus.GaugeValue, n.AgeSeconds, n.ID, n.Role)
		}
		for _, s := range n.Services {
			ch <- prometheus.MustNewConstMetric(topologyDescs[4], prometheus.GaugeValue, 1, n.ID, n.Role, s.Name, s.State)
		}
	}
	for key, count := range counts {
		ch <- prometheus.MustNewConstMetric(topologyDescs[2], prometheus.GaugeValue, count, key[0], key[1])
	}
}

// Filter only the old aggregate collector: each runtime gets its own store and
// topology source, even when several runtimes coexist in an integration test.
type filteredDefault struct{}

func (filteredDefault) Gather() ([]*dto.MetricFamily, error) {
	families, err := prometheus.DefaultGatherer.Gather()
	out := families[:0]
	names := ",tayga_tenants,tayga_domains,tayga_users,tayga_users_enabled,tayga_mailboxes,tayga_messages,tayga_bytes_stored,tayga_calendars,tayga_contacts,tayga_sieve_scripts,tayga_outbound_queued,"
	for _, family := range families {
		if !strings.Contains(names, ","+family.GetName()+",") {
			out = append(out, family)
		}
	}
	return out, err
}
func Handler(store storage.Driver, source TopologySource) http.Handler {
	registry := prometheus.NewRegistry()
	registry.MustRegister(&collector{store: store}, &deploymentCollector{source: source})
	return promhttp.HandlerFor(prometheus.Gatherers{filteredDefault{}, registry}, promhttp.HandlerOpts{})
}
