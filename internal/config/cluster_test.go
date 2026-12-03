package config

import (
	"testing"
	"time"
)

func TestClusterConfigRequiresExplicitSafeTopology(t *testing.T) {
	valid := func() *Config {
		c := Default()
		c.Storage.Driver = "postgres"
		c.Storage.Postgres.DSN = "postgres://test/db"
		c.Cluster = ClusterConfig{Role: "backend", NodeID: "backend-a", Listen: ":8443", Endpoint: "https://backend-a.example:8443", CertFile: "node.pem", KeyFile: "node.key", CAFile: "ca.pem", Frontends: []string{"frontend-a"}, VolumeID: "production-volume"}
		return c
	}
	if err := valid().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Config){
		func(c *Config) { c.Storage.Driver = "sqlite" },
		func(c *Config) { c.Cluster.Role = "unknown" },
		func(c *Config) { c.Cluster.CAFile = "" },
		func(c *Config) { c.Cluster.Endpoint = "http://backend-a.example" },
		func(c *Config) { c.Cluster.Endpoint = "https://user:password@backend-a.example" },
		func(c *Config) { c.Cluster.NodeID = "" },
		func(c *Config) { c.Cluster.Frontends = nil },
		func(c *Config) { c.Cluster.VolumeID = "" },
		func(c *Config) { c.Cluster.Heartbeat = 15 * time.Second; c.Cluster.Timeout = 30 * time.Second },
		func(c *Config) { c.HA.Mode = "sticky" },
		func(c *Config) { c.XMPP.Enabled = true },
		func(c *Config) { c.Cluster.BasePort = 65530 },
		func(c *Config) { c.Cluster.MailSharding = true },
		func(c *Config) { c.Cluster.MailSharding = true; c.Cluster.MailPeers = []string{" "} },
		func(c *Config) { c.Cluster.MailPeers = []string{"frontend-a"} },
		func(c *Config) {
			c.Cluster.MailSharding = true
			c.Cluster.MailPeers = []string{"backend-a"}
			c.Cluster.BasePort = 65520
		},
		func(c *Config) {
			c.Cluster.MailSharding = true
			c.Cluster.MailPeers = []string{"backend-a"}
			c.Cluster.Listen = ":18091"
		},
	} {
		c := valid()
		mutate(c)
		if err := c.Validate(); err == nil {
			t.Fatal("unsafe cluster configuration accepted")
		}
	}
}

func TestClusterReportsRequireDurableOutboundQueue(t *testing.T) {
	for _, kind := range []string{"dmarc", "tlsrpt"} {
		c := Default()
		c.Storage.Driver = "postgres"
		c.Storage.Postgres.DSN = "postgres://test/db"
		c.Cluster = ClusterConfig{Role: "backend", MailSharding: true, MailPeers: []string{"backend-a"}, NodeID: "backend-a", Listen: ":8443", Endpoint: "https://backend-a.example:8443", CertFile: "node.pem", KeyFile: "node.key", CAFile: "ca.pem", Frontends: []string{"frontend-a"}, VolumeID: "volume"}
		if kind == "dmarc" {
			c.DMARC.Enabled = true
			c.DMARC.Report.Enabled = true
		} else {
			c.SMTP.TLSRPT.Enabled = true
		}
		if err := c.Validate(); err == nil {
			t.Fatal("reports accepted without outbound path", kind)
		}
		c.SMTP.OutboundDirect = true
		c.SMTP.Queue.Enabled = false
		if err := c.Validate(); err == nil {
			t.Fatal("reports accepted without durable queue", kind)
		}
		c.SMTP.Queue.Enabled = true
		if err := c.Validate(); err != nil {
			t.Fatal(kind, err)
		}
	}
}
