package metrics

import (
	"context"
	"fmt"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/tayga/tms/internal/topology"
)

type topologyFixture struct{ fail bool }

func (topologyFixture) Mode() string { return "cluster" }
func (f topologyFixture) Snapshot(context.Context) (topology.Snapshot, error) {
	if f.fail {
		return topology.Snapshot{}, fmt.Errorf("database unavailable")
	}
	return topology.Snapshot{Mode: "cluster", Available: true, Total: 2, Up: 1, Nodes: []topology.Node{{ID: "backend-a", Role: "backend", State: "ready", Alive: true, Services: []topology.Service{{Name: "smtp", State: "listening"}}}, {ID: "front-a", Role: "frontend", State: "unreachable", Services: []topology.Service{{Name: "https", State: "unknown"}}}}}, nil
}
func TestTopologyMetricsAreFreshAndFailureDoesNotReuseHealthyState(t *testing.T) {
	for _, fail := range []bool{false, true} {
		registry := prometheus.NewRegistry()
		registry.MustRegister(&deploymentCollector{source: topologyFixture{fail: fail}})
		families, e := registry.Gather()
		if e != nil {
			t.Fatal(e)
		}
		names := map[string]bool{}
		for _, f := range families {
			names[f.GetName()] = true
		}
		if names["tayga_node_up"] == fail {
			t.Fatal("healthy metrics reused after failure", fail, names)
		}
	}
	registry := prometheus.NewRegistry()
	registry.MustRegister(&deploymentCollector{source: topologyFixture{}})
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]float64{}
	for _, family := range families {
		if family.GetName() == "tayga_node_up" {
			for _, metric := range family.Metric {
				for _, label := range metric.Label {
					if label.GetName() == "node" {
						values[label.GetValue()] = metric.GetGauge().GetValue()
					}
				}
			}
		}
	}
	if len(values) != 2 || values["backend-a"] != 1 || values["front-a"] != 0 {
		t.Fatal(values)
	}
}
