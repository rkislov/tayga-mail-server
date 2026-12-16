package config

import (
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ClusterConfig is bootstrap-only. Workspace and Files have exclusive service
// groups; mail, collaboration and Mattermost accounts use active backend owners.
type ClusterConfig struct {
	// Workspace must not start another Mattermost service, but its Outlook
	// links can still use the chat service running on a backend owner.
	RuntimeExternalChat bool `yaml:"-" json:"-"`

	RuntimeMailWorker        bool          `yaml:"-" json:"-"`
	RuntimeWorkspace         bool          `yaml:"-" json:"-"`
	MailSharding             bool          `yaml:"mail_sharding"`
	MailPeers                []string      `yaml:"mail_peers"`
	MeetingRouting           bool          `yaml:"meeting_routing"`
	MeetingRooms             int           `yaml:"meeting_rooms"`
	MeetingSite              string        `yaml:"meeting_site"`
	MeetingTenantSlots       int           `yaml:"meeting_tenant_slots"`
	MeetingExclusiveWebinars bool          `yaml:"meeting_exclusive_webinars"`
	RuntimeIncarnation       string        `yaml:"-" json:"-"`
	Role                     string        `yaml:"role"`
	NodeID                   string        `yaml:"node_id"`
	Listen                   string        `yaml:"listen"`
	Endpoint                 string        `yaml:"endpoint"`
	Capacity                 int           `yaml:"capacity"`
	Timeout                  time.Duration `yaml:"timeout"`
	Heartbeat                time.Duration `yaml:"heartbeat"`
	CertFile                 string        `yaml:"cert_file"`
	KeyFile                  string        `yaml:"key_file"`
	CAFile                   string        `yaml:"ca_file"`
	Frontends                []string      `yaml:"frontends"`
	// BasePort reserves ten loopback ports, or twenty with MailSharding.
	BasePort    int    `yaml:"base_port"`
	VolumeID    string `yaml:"volume_id"`
	FenceHelper string `yaml:"fence_helper"`
}

var meetingSitePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func (c *ClusterConfig) validateMeetingRouting(server *Config) error {
	if !c.MeetingRouting {
		if c.MeetingRooms != 0 || c.MeetingSite != "" || c.MeetingTenantSlots != 0 || c.MeetingExclusiveWebinars {
			return fmt.Errorf("meeting coordinator options require cluster.meeting_routing")
		}
		return nil
	}
	if c.Role == "" {
		return fmt.Errorf("cluster.meeting_routing requires a dynamic cluster role")
	}
	if c.MeetingTenantSlots < 0 || c.MeetingTenantSlots > 2147483647 {
		return fmt.Errorf("cluster.meeting_tenant_slots must be between 0 and 2147483647")
	}
	if c.MeetingSite != "" && !meetingSitePattern.MatchString(c.MeetingSite) {
		return fmt.Errorf("cluster.meeting_site must contain 1..64 ASCII letters, digits, dots, underscores or hyphens")
	}
	if c.MeetingRooms == 0 {
		return nil
	}
	if c.Role != "backend" || c.MeetingRooms < 1 || c.MeetingRooms > 1024 {
		return fmt.Errorf("cluster.meeting_rooms must be zero or 1..1024 on a backend")
	}
	if c.MeetingSite == "" {
		return fmt.Errorf("cluster.meeting_site is required on a meeting coordinator")
	}
	if len(server.Meetings.Nodes) == 0 {
		return fmt.Errorf("cluster.meeting_rooms requires meetings.nodes")
	}
	return nil
}

func (c *ClusterConfig) Validate(server *Config) error {
	if err := c.validateMeetingRouting(server); err != nil {
		return err
	}
	if c.Role == "" {
		return nil
	}
	if c.Role != "frontend" && c.Role != "backend" {
		return fmt.Errorf("cluster.role must be frontend or backend")
	}
	if server.Storage.Driver != "postgres" {
		return fmt.Errorf("cluster requires PostgreSQL")
	}
	if c.CertFile == "" || c.KeyFile == "" || c.CAFile == "" {
		return fmt.Errorf("cluster.cert_file, key_file and ca_file are required for mutual TLS")
	}
	if server.HA.Mode != "" && server.HA.Mode != "none" {
		return fmt.Errorf("cluster roles cannot be combined with ha.mode %q", server.HA.Mode)
	}
	if c.MailSharding && ((server.DMARC.Enabled && server.DMARC.Report.Enabled) || server.SMTP.TLSRPT.Enabled) {
		outbound := server.SMTP.OutboundDirect || strings.TrimSpace(server.SMTP.Relay.Host) != "" || (server.SMTP.DLP.Enabled && strings.TrimSpace(server.SMTP.DLP.Host) != "")
		if !server.SMTP.Queue.Enabled || !outbound {
			return fmt.Errorf("cluster mail reports require smtp.queue and an outbound relay or direct delivery")
		}
	}
	if c.Timeout == 0 {
		c.Timeout = 30 * time.Second
	}
	if c.Heartbeat == 0 {
		c.Heartbeat = 5 * time.Second
	}
	if c.Timeout < time.Second || c.Timeout > 5*time.Minute || c.Heartbeat <= 0 || c.Heartbeat >= c.Timeout/2 {
		return fmt.Errorf("cluster heartbeat must be positive and less than half the timeout (1s..5m)")
	}
	if c.Capacity == 0 {
		c.Capacity = 1
	}
	if c.Capacity < 1 || c.Capacity > 1000000 {
		return fmt.Errorf("cluster.capacity is out of range")
	}
	if c.BasePort == 0 {
		c.BasePort = 18080
	}
	if c.BasePort < 1024 || c.BasePort > 65525 {
		return fmt.Errorf("cluster.base_port must reserve ten non-privileged ports")
	}
	if c.MailSharding && c.BasePort > 65515 {
		return fmt.Errorf("mail sharding requires twenty consecutive internal ports")
	}
	if c.Role == "backend" {
		if c.MailSharding && len(c.MailPeers) == 0 {
			return fmt.Errorf("cluster.mail_peers must pin backend certificates when mail_sharding is enabled")
		}
		for _, name := range c.MailPeers {
			if strings.TrimSpace(name) == "" || name != strings.TrimSpace(name) || strings.ContainsAny(name, "\r\n\x00") {
				return fmt.Errorf("cluster.mail_peers contains an invalid certificate name")
			}
			for _, frontend := range c.Frontends {
				if name == frontend {
					return fmt.Errorf("backend and frontend certificate names must be distinct")
				}
			}
		}
		if c.FenceHelper != "" && !filepath.IsAbs(c.FenceHelper) {
			return fmt.Errorf("cluster.fence_helper must be an absolute executable path")
		}
		if strings.TrimSpace(c.VolumeID) == "" || len(c.VolumeID) > 128 || strings.ContainsAny(c.VolumeID, "\r\n\x00") {
			return fmt.Errorf("cluster.volume_id must identify the mounted shared volume")
		}
		u, err := url.Parse(c.Endpoint)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("cluster.endpoint must be an HTTPS origin")
		}
		if strings.TrimSpace(c.NodeID) == "" || len(c.NodeID) > 128 || strings.ContainsAny(c.NodeID, "\r\n\x00") {
			return fmt.Errorf("cluster.node_id is required")
		}
		if _, _, err := net.SplitHostPort(c.Listen); err != nil {
			return fmt.Errorf("cluster.listen must be host:port")
		}
		_, port, _ := net.SplitHostPort(c.Listen)
		if listenPort, e := strconv.Atoi(port); e == nil {
			last := c.BasePort + 8
			if c.MailSharding {
				last = c.BasePort + 18
			}
			if listenPort >= c.BasePort && listenPort <= last {
				return fmt.Errorf("cluster.listen overlaps the internal worker ports")
			}
		}
		if len(c.Frontends) == 0 {
			return fmt.Errorf("cluster.frontends must pin trusted frontend certificate names")
		}
		for _, name := range c.Frontends {
			if strings.TrimSpace(name) == "" || name != strings.TrimSpace(name) || strings.ContainsAny(name, "\r\n\x00") {
				return fmt.Errorf("cluster.frontends contains an invalid certificate name")
			}
		}
	}
	return nil
}

// ChatAvailable includes clusters where this process only serves Workspace.
func (c *Config) ChatAvailable() bool {
	return c.Mattermost.Enabled || c.Cluster.RuntimeExternalChat
}
