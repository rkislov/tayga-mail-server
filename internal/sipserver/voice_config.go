package sipserver

import (
	"encoding/binary"
	"fmt"
	"regexp"
	"strings"
)

type VoiceConfig struct {
	Voicemail bool         `json:"voicemail"`
	Recording bool         `json:"recording"`
	Menus     []VoiceMenu  `json:"menus"`
	Queues    []VoiceQueue `json:"queues"`
}

type VoiceMenu struct {
	Extension string            `json:"extension"`
	Prompt    []byte            `json:"prompt"`
	Options   map[string]string `json:"options"`
	TimeoutTo string            `json:"timeout_to"`
}

type VoiceQueue struct {
	Extension   string               `json:"extension"`
	Agents      []string             `json:"agents"`
	WaitSeconds int                  `json:"wait_seconds"`
	TimeoutTo   string               `json:"timeout_to"`
	RequireJoin bool                 `json:"require_join"`
	Strategy    string               `json:"strategy,omitempty"`
	WrapSeconds int                  `json:"wrap_seconds,omitempty"`
	Callback    *QueueCallbackConfig `json:"callback,omitempty"`
	callbackPCM []byte
}

type QueueCallbackConfig struct {
	Digit    string   `json:"digit"`
	Prompt   []byte   `json:"prompt"`
	Trunk    string   `json:"trunk,omitempty"`
	Prefixes []string `json:"prefixes,omitempty"`
}

var callbackPrefix = regexp.MustCompile(`^\+[1-9][0-9]{0,14}$`)

type voiceMenu struct {
	VoiceMenu
	pcm []byte
}

type tenantVoice struct {
	config               VoiceConfig
	notificationConfig   *voiceNotifications
	prompts              map[string][]byte
	voicemail, recording bool
	menus                map[string]voiceMenu
	queues               map[string]*VoiceQueue
}

func compileVoice(cfg VoiceConfig, notificationConfig *voiceNotifications) (*tenantVoice, error) {
	prompts, err := compileNotifications(notificationConfig.effective())
	if err != nil {
		return nil, err
	}
	v := &tenantVoice{config: cfg, notificationConfig: notificationConfig, prompts: prompts,
		voicemail: cfg.Voicemail, recording: cfg.Recording, menus: make(map[string]voiceMenu), queues: make(map[string]*VoiceQueue)}
	for _, q := range cfg.Queues {
		if !validExtension(q.Extension) || v.queues[q.Extension] != nil || len(q.Agents) == 0 || q.WaitSeconds < 5 || q.WaitSeconds > 300 || q.TimeoutTo != "" && !validExtension(q.TimeoutTo) {
			return nil, fmt.Errorf("invalid SIP queue %q", q.Extension)
		}
		if (q.Strategy != "" && q.Strategy != "ordered" && q.Strategy != "longest_idle") || q.WrapSeconds < 0 || q.WrapSeconds > 3600 {
			return nil, fmt.Errorf("invalid distribution or wrap-up time for SIP queue %q", q.Extension)
		}
		if c := q.Callback; c != nil {
			if len(c.Digit) != 1 || !strings.Contains("0123456789*#", c.Digit) ||
				(c.Trunk == "") != (len(c.Prefixes) == 0) || len(c.Prefixes) > 32 {
				return nil, fmt.Errorf("invalid callback digit, trunk or prefixes for SIP queue %q", q.Extension)
			}
			for _, prefix := range c.Prefixes {
				if !callbackPrefix.MatchString(prefix) {
					return nil, fmt.Errorf("invalid callback prefix %q for SIP queue %q", prefix, q.Extension)
				}
			}
			pcm, err := promptPCM(c.Prompt)
			if err != nil {
				return nil, fmt.Errorf("SIP queue %s callback: %w", q.Extension, err)
			}
			q.callbackPCM = pcm
		}
		unique := map[string]bool{}
		for _, agent := range q.Agents {
			if !validExtension(agent) || agent == q.Extension || unique[agent] {
				return nil, fmt.Errorf("invalid or duplicate queue agent %q", agent)
			}
			unique[agent] = true
		}
		v.queues[q.Extension] = &q
	}
	for _, m := range cfg.Menus {
		if !validExtension(m.Extension) || v.queues[m.Extension] != nil || v.menus[m.Extension].Extension != "" || len(m.Options) == 0 || m.TimeoutTo != "" && !validExtension(m.TimeoutTo) {
			return nil, fmt.Errorf("invalid SIP menu %q", m.Extension)
		}
		pcm := prompts[promptIVR]
		if len(m.Prompt) != 0 {
			pcm, err = promptPCM(m.Prompt)
			if err != nil {
				return nil, fmt.Errorf("SIP menu %s: %w", m.Extension, err)
			}
		}
		for digit, to := range m.Options {
			if len(digit) != 1 || !(digit[0] >= '0' && digit[0] <= '9' || digit[0] == '*' || digit[0] == '#') || !validExtension(to) || to == m.Extension {
				return nil, fmt.Errorf("invalid SIP menu option %q", digit)
			}
		}
		v.menus[m.Extension] = voiceMenu{VoiceMenu: m, pcm: pcm}
	}
	return v, nil
}

// promptPCM accepts normal mono PCM WAV and ignores ancillary RIFF chunks.
func promptPCM(wav []byte) ([]byte, error) {
	bad := fmt.Errorf("prompt must be mono 8 kHz 16-bit PCM WAV, up to 30 seconds")
	if len(wav) < 44 || len(wav) > MaxVoicePromptBytes || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		return nil, bad
	}
	var audio []byte
	format := false
	for pos := 12; pos+8 <= len(wav); {
		tag := string(wav[pos : pos+4])
		n := int(binary.LittleEndian.Uint32(wav[pos+4 : pos+8]))
		pos += 8
		if n < 0 || n > len(wav)-pos {
			return nil, bad
		}
		block := wav[pos : pos+n]
		switch tag {
		case "fmt ":
			format = n >= 16 && binary.LittleEndian.Uint16(block[:2]) == 1 && binary.LittleEndian.Uint16(block[2:4]) == 1 && binary.LittleEndian.Uint32(block[4:8]) == 8000 && binary.LittleEndian.Uint16(block[14:16]) == 16
		case "data":
			audio = block
		}
		pos += n + n%2
	}
	if !format || len(audio) < 2 || len(audio) > 30*16000 || len(audio)%2 != 0 {
		return nil, bad
	}
	return audio, nil
}
