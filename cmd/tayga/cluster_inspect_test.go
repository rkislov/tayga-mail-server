package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
	"gopkg.in/yaml.v3"
)

func TestClusterCLIInspectionUsesConfiguredTimeoutAndIsReadOnly(t *testing.T) {
	st, dsn := postgresfixture.Open(t)
	ctx := context.Background()
	directory := &cluster.Directory{DB: st.DB()}
	if err := directory.Init(ctx); err != nil {
		t.Fatal(err)
	}
	node := cluster.Node{ID: "inspected", Incarnation: uuid.NewString(), URL: "https://node:8443", Capacity: 1}
	if err := directory.Register(ctx, node); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '2 seconds'`); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Storage.Driver = "postgres"
	cfg.Storage.Postgres.DSN = dsn
	cfg.Cluster.Timeout = time.Second
	bytes, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "operator.yaml")
	if err = os.WriteFile(file, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = write
	defer func() { os.Stdout = stdout; read.Close(); write.Close() }()
	err = runClusterControl([]string{"inspect", "-config", file, "-account", "not-yet-assigned"})
	write.Close()
	os.Stdout = stdout
	if err != nil {
		t.Fatal(err)
	}
	output, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	var view cluster.Inspection
	if err = json.Unmarshal(output, &view); err != nil {
		t.Fatal(err)
	}
	if view.TimeoutSeconds != 1 || len(view.Nodes) != 1 || view.Nodes[0].Alive || view.Assignment.State != "unassigned" || view.TotalAssignments != 0 {
		t.Fatalf("invalid operator snapshot: %s", output)
	}
}
