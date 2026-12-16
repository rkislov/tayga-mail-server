package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func testClusterBackend() *Config {
	c := Default()
	c.Storage.Driver = "postgres"
	c.Storage.Postgres.DSN = "postgres://test/db"
	c.Cluster = ClusterConfig{Role: "backend", NodeID: "backend-a", Listen: ":8443", Endpoint: "https://backend-a.example:8443", CertFile: "node.pem", KeyFile: "node.key", CAFile: "ca.pem", Frontends: []string{"frontend-a"}, VolumeID: "production-volume"}
	return c
}

func TestClusterConfigRequiresExplicitSafeTopology(t *testing.T) {
	if err := testClusterBackend().Validate(); err != nil {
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
		c := testClusterBackend()
		mutate(c)
		if err := c.Validate(); err == nil {
			t.Fatal("unsafe cluster configuration accepted")
		}
	}
}

func TestClusterMeetingRouting(t *testing.T) {
	c := testClusterBackend()
	if c.Cluster.MeetingRouting || c.Cluster.MeetingRooms != 0 || c.Cluster.MeetingSite != "" || c.Cluster.MeetingTenantSlots != 0 || c.Cluster.MeetingExclusiveWebinars {
		t.Fatal("meeting routing must be opt-in")
	}
	if err := yaml.Unmarshal([]byte("meeting_routing: true\nmeeting_rooms: 256\nmeeting_site: DC_1.a-z\n"), &c.Cluster); err != nil {
		t.Fatal(err)
	}
	if !c.Cluster.MeetingRouting || c.Cluster.MeetingRooms != 256 || c.Cluster.MeetingSite != "DC_1.a-z" {
		t.Fatal("meeting routing YAML keys were not decoded")
	}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "meetings.nodes") {
		t.Fatalf("coordinator without media nodes: %v", err)
	}
	c.Meetings = MeetingsConfig{
		Nodes:         []MeetingNodeConfig{{URL: "https://media.example:8443", Capacity: 100}},
		MediaTokenEnv: "TAYGA_MEDIA_TOKEN",
	}
	for _, tt := range []struct {
		name, role      string
		enabled         bool
		rooms           int
		site, wantError string
	}{
		{"standalone", "", true, 0, "", "meeting_routing"},
		{"rooms disabled", "backend", false, 1, "", "meeting_routing"},
		{"site disabled", "frontend", false, 0, "dc1", "meeting_routing"},
		{"frontend", "frontend", true, 0, "", ""},
		{"frontend preference", "frontend", true, 0, "DC_1.a-z", ""},
		{"frontend capacity", "frontend", true, 1, "dc1", "meeting_rooms"},
		{"non-coordinator", "backend", true, 0, "", ""},
		{"minimum", "backend", true, 1, "D", ""},
		{"maximum", "backend", true, 1024, strings.Repeat("a", 64), ""},
		{"negative", "backend", true, -1, "dc1", "meeting_rooms"},
		{"excess", "backend", true, 1025, "dc1", "meeting_rooms"},
		{"missing site", "backend", true, 1, "", "meeting_site"},
		{"long site", "frontend", true, 0, strings.Repeat("a", 65), "meeting_site"},
		{"non-ASCII site", "backend", true, 1, "ЦОД", "meeting_site"},
		{"whitespace", "backend", true, 1, "dc1 ", "meeting_site"},
		{"separator", "frontend", true, 0, "dc:1", "meeting_site"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testClusterBackend()
			cfg.Cluster.Role = tt.role
			cfg.Cluster.MeetingRouting = tt.enabled
			cfg.Cluster.MeetingRooms = tt.rooms
			cfg.Cluster.MeetingSite = tt.site
			if tt.rooms != 0 {
				cfg.Meetings = c.Meetings
			}
			err := cfg.Validate()
			if tt.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("Validate() = %v, want error field %q", err, tt.wantError)
			}
		})
	}
}

func TestClusterMeetingCapacityConfig(t *testing.T) {
	for _, tt := range []struct {
		yaml string
		want string
	}{
		{"meeting_tenant_slots: 10", "meeting_routing"},
		{"meeting_exclusive_webinars: true", "meeting_routing"},
		{"meeting_routing: true\nmeeting_tenant_slots: -1", "meeting_tenant_slots"},
		{"meeting_routing: true\nmeeting_tenant_slots: 10000\nmeeting_exclusive_webinars: true", ""},
	} {
		c := testClusterBackend()
		if err := yaml.Unmarshal([]byte(tt.yaml), &c.Cluster); err != nil {
			t.Fatal(err)
		}
		err := c.Validate()
		if tt.want != "" {
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("%q: expected %s error, got %v", tt.yaml, tt.want, err)
			}
		} else if err != nil || c.Cluster.MeetingTenantSlots != 10000 || !c.Cluster.MeetingExclusiveWebinars {
			t.Fatalf("valid capacity settings not accepted: %v", err)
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
