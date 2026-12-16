package config

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/pion/stun/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

// MeetingsConfig enables browser meetings when external media nodes are configured.
type MeetingsConfig struct {
	NodesPerRoom  int                 `yaml:"nodes_per_room"`
	Recording     bool                `yaml:"recording"`
	AutoRecord    bool                `yaml:"auto_record"`
	RoomCapacity  int                 `yaml:"room_capacity"`
	Nodes         []MeetingNodeConfig `yaml:"nodes"`
	MediaTokenEnv string              `yaml:"media_token_env"`
	MediaCAFile   string              `yaml:"media_ca_file"`
	TURNURLs      []string            `yaml:"turn_urls"`
	TURNSecretEnv string              `yaml:"turn_secret_env"`
}

type MeetingNodeConfig struct {
	URL      string `yaml:"url"`
	Capacity int    `yaml:"capacity"`
}

var mediaEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (c MeetingsConfig) Validate() error {
	if c.AutoRecord && (!c.Recording || len(c.Nodes) == 0) {
		return fmt.Errorf("meetings.auto_record requires recording and configured media nodes")
	}
	if c.NodesPerRoom < 0 || c.NodesPerRoom > len(c.Nodes) || c.NodesPerRoom > 8 || c.NodesPerRoom > 1 && c.RoomCapacity <= meetingmedia.StageSize {
		return fmt.Errorf("meetings.nodes_per_room requires 2..8 configured nodes and room_capacity above 20, or 0/1 for single-node placement")
	}
	if c.RoomCapacity != 0 {
		if c.RoomCapacity < meetingmedia.WebinarStageSize || c.RoomCapacity > meetingmedia.MaxStageSize {
			return fmt.Errorf("meetings.room_capacity must be 0 (legacy) or 6..500")
		}
		count := max(1, c.NodesPerRoom)
		fits, larger := 0, 0
		for _, node := range c.Nodes {
			if node.Capacity >= c.RoomCapacity/count {
				fits++
			}
			if node.Capacity > c.RoomCapacity/count {
				larger++
			}
		}
		if fits < count || larger < c.RoomCapacity%count {
			return fmt.Errorf("meetings.room_capacity exceeds configured media group capacity")
		}
	}
	if len(c.Nodes) == 0 {
		if c.MediaTokenEnv != "" || c.MediaCAFile != "" || len(c.TURNURLs) != 0 || c.TURNSecretEnv != "" {
			return fmt.Errorf("meetings.nodes is required when configuring video meetings")
		}
		return nil
	}
	if len(c.Nodes) > 32 || !mediaEnvName.MatchString(c.MediaTokenEnv) {
		return fmt.Errorf("meetings requires up to 32 nodes and a media_token_env")
	}
	seen := map[string]bool{}
	for _, node := range c.Nodes {
		key := strings.ToLower(node.URL)
		if !meetingmedia.ValidOrigin(node.URL) || node.Capacity < meetingmedia.WebinarStageSize || node.Capacity > meetingmedia.MaxAudience || seen[key] {
			return fmt.Errorf("meetings nodes require unique HTTPS origins and capacity from %d to %d", meetingmedia.WebinarStageSize, meetingmedia.MaxAudience)
		}
		seen[key] = true
	}
	if len(c.TURNURLs) > 4 || (len(c.TURNURLs) != 0) != (c.TURNSecretEnv != "") ||
		c.TURNSecretEnv != "" && !mediaEnvName.MatchString(c.TURNSecretEnv) {
		return fmt.Errorf("meetings TURN requires up to four turn_urls and a turn_secret_env")
	}
	for _, value := range c.TURNURLs {
		uri, err := stun.ParseURI(value)
		if err != nil || (uri.Scheme != stun.SchemeTypeTURN && uri.Scheme != stun.SchemeTypeTURNS) {
			return fmt.Errorf("meetings.turn_urls must contain valid turn: or turns: URLs")
		}
	}
	return nil
}
