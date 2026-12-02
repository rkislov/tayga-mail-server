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
