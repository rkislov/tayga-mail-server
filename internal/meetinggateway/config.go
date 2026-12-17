// SPDX-License-Identifier: Apache-2.0
// Package meetinggateway bridges a trusted SIP trunk to explicitly mapped
// Tayga meetings. It has no access to the private SFU control token.
package meetinggateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/tayga/tms/internal/meetingmedia"
)

// MaxLines limits the complete trunk, including calls still being admitted.
const MaxLines = 460

// MaxHDPorts counts video calls, including any associated presentation.
const MaxHDPorts = 50
const maxConfigBytes = 256 << 10

type Config struct {
	ForceVideoTranscode bool           `json:"force_video_transcode,omitempty"`
	TranscodePool       *TranscodePool `json:"transcode_pool,omitempty"`
	AudioHelper         string         `json:"audio_helper,omitempty"`
	Control             *Control       `json:"control,omitempty"`
	FFmpeg              string         `json:"video_ffmpeg,omitempty"`
	HDPorts             int            `json:"hd_ports,omitempty"`
	MaxTranscodes       int            `json:"max_transcodes,omitempty"`
	Listen              string         `json:"listen"`
	TrustedPeer         string         `json:"trusted_peer"`
	Origin              string         `json:"origin"`
	CAFile              string         `json:"ca_file,omitempty"`
	Routes              []Route        `json:"routes"`
}

// Line is an invited Tayga user on a multi-line extension. No credential
// values are embedded in configuration or accepted from SIP headers.
type Line struct {
	TokenEnv  string `json:"token_env,omitempty"`
	TokenFile string `json:"token_file,omitempty"`
}

type Route struct {
	Lines     []Line `json:"lines,omitempty"`
	Number    string `json:"number"`
	Room      string `json:"room"`
	TokenEnv  string `json:"token_env,omitempty"`
	TokenFile string `json:"token_file,omitempty"`
	Video     bool   `json:"video,omitempty"`
}

var (
	extension = regexp.MustCompile("^[0-9]{1,20}$")
	roomID    = regexp.MustCompile("^tms-[a-f0-9]{32}$")
	envName   = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")
)

func ReadConfig(path string) (Config, error) {
	var cfg Config
	f, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil || len(data) > maxConfigBytes {
		return cfg, errors.New("cannot read gateway configuration or size exceeds 256 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&cfg) != nil || decoder.Decode(new(any)) != io.EOF {
		return cfg, errors.New("invalid gateway JSON configuration")
	}
	return cfg, cfg.validate()
}

func endpoint(value string) (netip.AddrPort, bool) {
	a, err := netip.ParseAddrPort(value)
	return a, err == nil && a.Port() > 0 && a.Addr().Is4() && (a.Addr().IsPrivate() || a.Addr().IsLoopback())
}

func (cfg Config) validate() error {
	if err := cfg.Control.validate(); err != nil {
		return err
	}
	if _, ok := endpoint(cfg.Listen); !ok {
		return errors.New("listen requires an explicit private or loopback IPv4 address and UDP port")
	}
	if _, ok := endpoint(cfg.TrustedPeer); !ok || cfg.Listen == cfg.TrustedPeer {
		return errors.New("trusted_peer must be a distinct private or loopback IPv4 UDP endpoint")
	}
	if !meetingmedia.ValidOrigin(cfg.Origin) {
		return errors.New("origin must be an HTTPS origin without a path")
	}
	if cfg.HDPorts < 0 || cfg.HDPorts > MaxHDPorts {
		return errors.New("hd_ports must be 0..50")
	}
	if err := cfg.TranscodePool.validate(cfg.FFmpeg); err != nil {
		return err
	}
	if cfg.FFmpeg == "" && cfg.TranscodePool == nil && cfg.MaxTranscodes != 0 || cfg.MaxTranscodes < 0 || cfg.MaxTranscodes > MaxHDPorts {
		return errors.New("max_transcodes needs video_ffmpeg or transcode_pool and must be 0..50 (0 uses the default)")
	}
	if cfg.FFmpeg != "" {
		info, err := os.Stat(cfg.FFmpeg)
		if !filepath.IsAbs(cfg.FFmpeg) || err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return errors.New("video_ffmpeg requires an absolute path to an executable file")
		}
	}
	if len(cfg.Routes) < 1 || cfg.LineCount() > MaxLines {
		return fmt.Errorf("configure 1 to %d gateway lines in total", MaxLines)
	}
	seen := map[string]bool{}
	type identity struct {
		room  string
		token [32]byte
	}
	users := map[identity]bool{}
	for i, r := range cfg.Routes {
		if !extension.MatchString(r.Number) || seen[r.Number] || !roomID.MatchString(r.Room) {
			return fmt.Errorf("route %d requires a unique extension and a Tayga room", i+1)
		}
		if r.Lines != nil && (len(r.Lines) == 0 || r.TokenEnv != "" || r.TokenFile != "") {
			return fmt.Errorf("route %d requires non-empty lines or one credential reference", i+1)
		}
		for j, line := range r.expand() {
			if (line.TokenFile != "") == (line.TokenEnv != "") || line.TokenFile != "" && !filepath.IsAbs(line.TokenFile) || line.TokenEnv != "" && !envName.MatchString(line.TokenEnv) {
				return fmt.Errorf("route %d line %d requires either token_env or an absolute token_file", i+1, j+1)
			}
			token, err := line.token()
			if err != nil {
				return fmt.Errorf("route %d line %d: %w", i+1, j+1, err)
			}
			id := identity{line.Room, sha256.Sum256([]byte(token))}
			if users[id] {
				return fmt.Errorf("route %d line %d repeats a token for the same meeting", i+1, j+1)
			}
			users[id] = true
		}
		seen[r.Number] = true
	}
	return nil
}

// LineCount includes the one-line form retained for existing deployments.
func (cfg Config) LineCount() int {
	n := 0
	for _, r := range cfg.Routes {
		n += max(1, len(r.Lines))
	}
	return n
}

func (r Route) expand() []Route {
	if r.Lines == nil {
		return []Route{r}
	}
	result := make([]Route, len(r.Lines))
	for i, line := range r.Lines {
		result[i] = Route{Number: r.Number, Room: r.Room, Video: r.Video, TokenEnv: line.TokenEnv, TokenFile: line.TokenFile}
	}
	return result
}

// An external credential manager may atomically rotate a short-lived access
// token without restarting the SIP service. Never follow a symlink.
func (r Route) token() (string, error) {
	token := os.Getenv(r.TokenEnv)
	if r.TokenFile != "" {
		info, err := os.Lstat(r.TokenFile)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
			return "", errors.New("token_file must be a private regular file (0600)")
		}
		f, err := os.Open(r.TokenFile)
		if err != nil {
			return "", err
		}
		defer f.Close()
		now, err := f.Stat()
		if err != nil || !os.SameFile(info, now) || now.Mode().Perm()&0077 != 0 {
			return "", errors.New("token_file replaced while opening")
		}
		b, err := io.ReadAll(io.LimitReader(f, 8193))
		if err != nil {
			return "", err
		}
		token = strings.TrimSpace(string(b))
	}
	if len(token) < 16 || len(token) > 8192 || strings.IndexFunc(token, func(ch rune) bool { return ch <= 32 || ch >= 127 }) >= 0 {
		return "", errors.New("missing or malformed gateway access token")
	}
	return token, nil
}
