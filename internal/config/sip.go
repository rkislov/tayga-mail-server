package config

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// SIPConfig enables office SIP on a specific interface.
type SIPConfig struct {
	Registrars   []SIPRegistrar         `yaml:"registrars,omitempty"`
	Enabled      bool                   `yaml:"enabled"`
	Listen       string                 `yaml:"listen"`
	TCPListen    string                 `yaml:"tcp_listen,omitempty"`
	DTLSListen   string                 `yaml:"dtls_listen,omitempty"`
	Trunk        *SIPTrunkConfig        `yaml:"trunk,omitempty"`
	Trunks       []SIPTrunkConfig       `yaml:"trunks,omitempty"`
	Dialplan     []SIPDialRule          `yaml:"dialplan,omitempty"`
	WebRTC       *SIPWebRTCConfig       `yaml:"webrtc,omitempty"`
	TLS          *SIPTLSConfig          `yaml:"tls,omitempty"`
	Security     SIPSecurityConfig      `yaml:"security,omitempty"`
	Provisioning *SIPProvisioningConfig `yaml:"provisioning,omitempty"`
}

type SIPSecurityConfig struct {
	AllowedNetworks []string `yaml:"allowed_networks,omitempty"`
	RequestsPerIP   int      `yaml:"requests_per_ip,omitempty"`
	RequestsTotal   int      `yaml:"requests_total,omitempty"`
	SHA256Only      bool     `yaml:"sha256_only,omitempty"`
}

func (c SIPSecurityConfig) Networks() ([]netip.Prefix, error) {
	if len(c.AllowedNetworks) > 256 || c.RequestsPerIP < 0 || c.RequestsPerIP > 10000 ||
		c.RequestsTotal < 0 || c.RequestsTotal > 100000 {
		return nil, fmt.Errorf("invalid SIP security limits")
	}
	networks := make([]netip.Prefix, 0, len(c.AllowedNetworks))
	for _, value := range c.AllowedNetworks {
		network, err := netip.ParsePrefix(value)
		if err != nil || network.Addr().Is4In6() || network.Bits() == 0 {
			return nil, fmt.Errorf("invalid SIP security network %q", value)
		}
		networks = append(networks, network.Masked())
	}
	return networks, nil
}

type SIPTLSConfig struct {
	Listen        string `yaml:"listen"`
	Host          string `yaml:"host"`
	CertFile      string `yaml:"cert_file"`
	KeyFile       string `yaml:"key_file"`
	RequirePhones bool   `yaml:"require_phones"`
}

type SIPProvisioningConfig struct {
	Listen          string                  `yaml:"listen"`
	AllowedNetworks []string                `yaml:"allowed_networks"`
	Registrar       string                  `yaml:"registrar"`
	Devices         []SIPProvisioningDevice `yaml:"devices"`
}

type SIPProvisioningDevice struct {
	MAC          string `yaml:"mac"`
	IP           string `yaml:"ip"`
	User         string `yaml:"user"`
	PasswordEnv  string `yaml:"password_env"`
	Profile      string `yaml:"profile"`
	Secure       bool   `yaml:"secure"`
	Filename     string `yaml:"filename,omitempty"`
	TemplateFile string `yaml:"template_file,omitempty"`
}

type SIPTrunkConfig struct {
	SRVDomain          string            `yaml:"srv_domain,omitempty" json:"srv_domain,omitempty"`
	SRVAddresses       []string          `yaml:"srv_addresses,omitempty" json:"srv_addresses,omitempty"`
	Backups            []string          `yaml:"backups,omitempty" json:"backups,omitempty"`
	HasPassword        bool              `yaml:"-" json:"-"`
	Name               string            `yaml:"name,omitempty" json:"name,omitempty"`
	Tenant             string            `yaml:"tenant" json:"tenant,omitempty"`
	Peer               string            `yaml:"peer" json:"peer,omitempty"`
	Domain             string            `yaml:"domain" json:"domain,omitempty"`
	Advertise          string            `yaml:"advertise" json:"advertise,omitempty"`
	MediaAdvertise     string            `yaml:"media_advertise" json:"media_advertise,omitempty"`
	MediaPorts         [2]uint16         `yaml:"media_ports" json:"media_ports,omitempty"`
	MediaNetworks      []string          `yaml:"media_networks" json:"media_networks,omitempty"`
	Username           string            `yaml:"username" json:"username,omitempty"`
	PasswordEnv        string            `yaml:"password_env" json:"password_env,omitempty"`
	Register           bool              `yaml:"register" json:"register,omitempty"`
	CallerID           string            `yaml:"caller_id" json:"caller_id,omitempty"`
	Inbound            map[string]string `yaml:"inbound" json:"inbound,omitempty"`
	OutboundPrefixes   []string          `yaml:"outbound_prefixes" json:"outbound_prefixes,omitempty"`
	OutboundExtensions []string          `yaml:"outbound_extensions" json:"outbound_extensions,omitempty"`
}

type SIPDialRule struct {
	Tenant     string   `yaml:"tenant" json:"tenant,omitempty"`
	Trunk      string   `yaml:"trunk" json:"trunk,omitempty"`
	Prefix     string   `yaml:"prefix" json:"prefix,omitempty"`
	Strip      int      `yaml:"strip" json:"strip,omitempty"`
	Prepend    string   `yaml:"prepend" json:"prepend,omitempty"`
	Extensions []string `yaml:"extensions" json:"extensions,omitempty"`
}

type SIPWebRTCConfig struct {
	Listen   string `yaml:"listen"`
	PublicIP string `yaml:"public_ip"`
}

var (
	sipNumber       = regexp.MustCompile(`^\+[1-9][0-9]{1,14}$`)
	sipNumberPrefix = regexp.MustCompile(`^\+[1-9][0-9]{0,14}$`)
	sipExtension    = regexp.MustCompile(`^[0-9]{2,8}$`)
	sipTrunkDomain  = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9.-]{0,251}[a-zA-Z0-9])?$`)
	sipTrunkUser    = regexp.MustCompile(`^[a-zA-Z0-9+_.-]{1,128}$`)
	sipEnvName      = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	sipDialDigits   = regexp.MustCompile(`^\+?[0-9]{1,24}$`)
)

// IsSIPTrunkNumber validates the international number format used in the dial plan.
func IsSIPTrunkNumber(number string) bool { return sipNumber.MatchString(number) }

func (c SIPConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	addr, err := netip.ParseAddrPort(c.Listen)
	if err != nil || !(addr.Addr().IsGlobalUnicast() || addr.Addr().IsLoopback()) || addr.Addr().Zone() != "" || addr.Port() == 0 {
		return fmt.Errorf("sip.listen must be a unicast IP address and a UDP port (for example 192.168.10.5:5060)")
	}
	if (c.Trunk != nil || len(c.Trunks) > 0 || len(c.Registrars) > 0 || c.WebRTC != nil) && !addr.Addr().Is4() {
		return fmt.Errorf("sip.listen must use IPv4 with SIP trunks or WebRTC")
	}
	for _, endpoint := range []string{c.TCPListen, c.DTLSListen} {
		if endpoint == "" {
			continue
		}
		ep, e := netip.ParseAddrPort(endpoint)
		if e != nil || ep.Addr() != addr.Addr() || !ep.Addr().Is4() || ep.Port() == 0 {
			return fmt.Errorf("SIP TCP and DTLS require the sip.listen IPv4 address and a port")
		}
	}
	if c.DTLSListen != "" && (c.TLS == nil || c.DTLSListen == c.Listen) {
		return fmt.Errorf("sip.dtls_listen needs sip.tls certificates and a distinct UDP port")
	}
	if c.TLS != nil {
		if c.TCPListen != "" && c.TCPListen == c.TLS.Listen {
			return fmt.Errorf("sip.tcp_listen must differ from sip.tls.listen")
		}
		listener, err := netip.ParseAddrPort(c.TLS.Listen)
		if err != nil || !sipUnicastIPv4(listener.Addr()) || !addr.Addr().Is4() || listener.Port() == 0 ||
			!sipTrunkDomain.MatchString(c.TLS.Host) || (c.TLS.CertFile == "") != (c.TLS.KeyFile == "") {
			return fmt.Errorf("sip.tls requires an IPv4 listener and host, with both or neither PEM paths")
		}
	}
	if c.Provisioning != nil {
		listener, err := netip.ParseAddrPort(c.Provisioning.Listen)
		if err != nil || !listener.Addr().Is4() || (!listener.Addr().IsPrivate() && !listener.Addr().IsLoopback()) || listener.Port() == 0 {
			return fmt.Errorf("sip.provisioning.listen requires a private IPv4 address and UDP port")
		}
		if _, err := c.Provisioning.Networks(); err != nil {
			return err
		}
	}
	if _, err := c.Security.Networks(); err != nil {
		return err
	}
	if err := c.ValidateRegistrars(); err != nil {
		return err
	}
	return c.validateRouting()
}

func (c SIPProvisioningConfig) Networks() ([]netip.Prefix, error) {
	if len(c.AllowedNetworks) == 0 {
		return nil, fmt.Errorf("sip.provisioning.allowed_networks requires at least one IPv4 CIDR")
	}
	networks := make([]netip.Prefix, 0, len(c.AllowedNetworks))
	for _, value := range c.AllowedNetworks {
		network, err := netip.ParsePrefix(strings.TrimSpace(value))
		if err != nil || !network.Addr().Is4() || network.Bits() == 0 {
			return nil, fmt.Errorf("invalid provisioning IPv4 CIDR %q", value)
		}
		networks = append(networks, network.Masked())
	}
	return networks, nil
}

func (c SIPConfig) TrunkList() []SIPTrunkConfig {
	if c.Trunk == nil {
		return c.Trunks
	}
	legacy := *c.Trunk
	if legacy.Name == "" {
		legacy.Name = "legacy"
	}
	return append([]SIPTrunkConfig{legacy}, c.Trunks...)
}

func (c SIPConfig) validateRouting() error {
	type routeKey struct{ group, value string }
	trunks := make(map[routeKey]SIPTrunkConfig)
	inbound := make(map[routeKey]routeKey)
	registrations := make(map[routeKey]bool)
	registeredDIDs := make(map[routeKey]routeKey)
	for _, t := range c.TrunkList() {
		key := routeKey{t.Tenant, t.Name}
		if !sipTrunkUser.MatchString(t.Name) || trunks[key].Name != "" {
			return fmt.Errorf("each SIP trunk needs a unique name within its organization")
		}
		if err := t.validate(); err != nil {
			return fmt.Errorf("SIP trunk %s/%s: %w", t.Tenant, t.Name, err)
		}
		trunks[key] = t
		for did := range t.Inbound {
			k := routeKey{t.Peer, did}
			if _, found := inbound[k]; found {
				return fmt.Errorf("ambiguous DID %s for SIP peer %s", did, t.Peer)
			}
			inbound[k] = key
		}
		if t.Register {
			k := routeKey{t.Peer, t.Username}
			if registrations[k] {
				return fmt.Errorf("duplicate registration identity for SIP peer %s", t.Peer)
			}
			registrations[k] = true
			if did := "+" + strings.TrimPrefix(t.Username, "+"); IsSIPTrunkNumber(did) {
				k := routeKey{t.Peer, did}
				if previous, found := registeredDIDs[k]; found && previous != key {
					return fmt.Errorf("ambiguous numeric registration identity %s for SIP peer %s", did, t.Peer)
				}
				registeredDIDs[k] = key
			}
		}
	}
	for key, t := range trunks {
		if len(t.Backups) > 3 || len(t.Backups) > 0 && t.CallerID == "" {
			return fmt.Errorf("SIP trunk %s needs a caller ID and at most three backups", t.Name)
		}
		seen := map[string]bool{t.Name: true}
		for _, name := range t.Backups {
			other, ok := trunks[routeKey{key.group, name}]
			if seen[name] || !ok || other.CallerID == "" {
				return fmt.Errorf("invalid or duplicate backup %q for SIP trunk %s", name, t.Name)
			}
			seen[name] = true
		}
	}
	for destination, owner := range registeredDIDs {
		if mapped, found := inbound[destination]; found && mapped != owner {
			return fmt.Errorf("SIP peer %s uses %s as the registration identity and a DID for different trunks", destination.group, destination.value)
		}
	}
	for i, rule := range c.Dialplan {
		t, found := trunks[routeKey{rule.Tenant, rule.Trunk}]
		if !found || t.CallerID == "" || !sipDialDigits.MatchString(rule.Prefix) ||
			rule.Strip < 0 || rule.Strip > len(rule.Prefix) || (rule.Prepend != "" && rule.Prepend != "+" && !sipDialDigits.MatchString(rule.Prepend)) || len(rule.Extensions) == 0 {
			return fmt.Errorf("invalid sip.dialplan rule %d: specify an outgoing trunk, prefix, rewrite and extensions", i+1)
		}
		for _, ext := range rule.Extensions {
			if !sipExtension.MatchString(ext) {
				return fmt.Errorf("invalid extension in sip.dialplan rule %d", i+1)
			}
		}
	}
	if c.WebRTC != nil {
		ice, err := netip.ParseAddrPort(c.WebRTC.Listen)
		if err != nil || !sipUnicastIPv4(ice.Addr()) || ice.Port() == 0 || c.WebRTC.Listen == c.Listen {
			return fmt.Errorf("sip.webrtc.listen requires a separate IPv4:UDP port")
		}
		if c.WebRTC.PublicIP != "" {
			ip, err := netip.ParseAddr(c.WebRTC.PublicIP)
			if err != nil || !sipUnicastIPv4(ip) {
				return fmt.Errorf("sip.webrtc.public_ip must be a unicast IPv4 address")
			}
		}
	}
	return nil
}

func (r SIPDialRule) Destination(extension, dialed string) (string, bool) {
	if !sipDialDigits.MatchString(dialed) || !strings.HasPrefix(dialed, r.Prefix) || r.Strip < 0 || r.Strip > len(dialed) {
		return "", false
	}
	for _, allowed := range r.Extensions {
		if allowed == extension {
			return r.Prepend + dialed[r.Strip:], true
		}
	}
	return "", false
}

func sipUnicastIPv4(ip netip.Addr) bool { return ip.Is4() && (ip.IsGlobalUnicast() || ip.IsLoopback()) }

func (c SIPTrunkConfig) validate() error {
	validAddrPort := func(value string) bool {
		addr, err := netip.ParseAddrPort(value)
		return err == nil && sipUnicastIPv4(addr.Addr()) && addr.Port() != 0
	}
	if c.Tenant == "" || !validAddrPort(c.Peer) || c.Domain != "" && !sipTrunkDomain.MatchString(c.Domain) {
		return fmt.Errorf("sip.trunk requires tenant, a peer IPv4:port, and an optional SIP domain")
	}
	if c.SRVDomain != "" {
		if c.CallerID == "" || len(c.SRVDomain) > 243 || !strings.Contains(c.SRVDomain, ".") {
			return fmt.Errorf("outbound SIP SRV requires a DNS domain and caller ID")
		}
		if _, err := netip.ParseAddr(c.SRVDomain); err == nil {
			return fmt.Errorf("SIP SRV requires a DNS name")
		}
		for _, part := range strings.Split(c.SRVDomain, ".") {
			if len(part) > 63 || !sipTrunkDomain.MatchString(part) {
				return fmt.Errorf("invalid SIP SRV domain")
			}
		}
	}
	if len(c.SRVAddresses) > 32 || len(c.SRVAddresses) > 0 && c.SRVDomain == "" {
		return fmt.Errorf("specify an SRV domain and at most 32 trusted addresses")
	}
	for _, value := range c.SRVAddresses {
		ip, err := netip.ParseAddr(value)
		if err != nil || !sipUnicastIPv4(ip) {
			return fmt.Errorf("invalid SIP SRV trusted address %q", value)
		}
	}
	if c.Advertise != "" && !validAddrPort(c.Advertise) {
		return fmt.Errorf("sip.trunk.advertise must be an IPv4:port")
	}
	if c.MediaAdvertise != "" {
		addr, err := netip.ParseAddr(c.MediaAdvertise)
		if err != nil || !sipUnicastIPv4(addr) {
			return fmt.Errorf("sip.trunk.media_advertise must be an IPv4 address")
		}
	}
	if lo, hi := int(c.MediaPorts[0]), int(c.MediaPorts[1]); lo < 1024 || lo%2 != 0 || hi%2 != 1 || hi-lo < 3 {
		return fmt.Errorf("sip.trunk.media_ports must contain at least four UDP ports starting even and ending odd")
	}
	for _, value := range c.MediaNetworks {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || !prefix.Addr().Is4() || prefix.Bits() == 0 {
			return fmt.Errorf("sip.trunk.media_networks must contain non-default IPv4 CIDRs")
		}
	}
	if (c.Username != "" || c.PasswordEnv != "" || c.Register) && (!sipTrunkUser.MatchString(c.Username) || (!c.HasPassword && !sipEnvName.MatchString(c.PasswordEnv))) {
		return fmt.Errorf("sip.trunk authentication requires a SIP username and password_env")
	}
	for number, extension := range c.Inbound {
		if !IsSIPTrunkNumber(number) || !sipExtension.MatchString(extension) {
			return fmt.Errorf("sip.trunk.inbound must map E.164 numbers to extensions")
		}
	}
	if c.CallerID != "" && !IsSIPTrunkNumber(c.CallerID) || len(c.OutboundPrefixes) > 0 && (c.CallerID == "" || len(c.OutboundExtensions) == 0) {
		return fmt.Errorf("sip.trunk outbound calls require a caller_id in E.164 and allowed outbound_extensions")
	}
	for _, prefix := range c.OutboundPrefixes {
		if !sipNumberPrefix.MatchString(prefix) {
			return fmt.Errorf("invalid sip.trunk.outbound_prefixes entry")
		}
	}
	for _, extension := range c.OutboundExtensions {
		if !sipExtension.MatchString(extension) {
			return fmt.Errorf("invalid sip.trunk.outbound_extensions entry")
		}
	}
	return nil
}

// SIPRegistrar binds local extensions to individually authenticated PBX
// accounts. Peers are ordered fallbacks, and also bound the SRV answer set.
type SIPRegistrar struct {
	Tenant         string             `yaml:"tenant"`
	Domain         string             `yaml:"domain"`
	Transport      string             `yaml:"transport"`
	Peers          []string           `yaml:"peers"`
	SRVDomain      string             `yaml:"srv_domain,omitempty"`
	ReturnPeers    []string           `yaml:"return_peers,omitempty"`
	SourceNetworks []string           `yaml:"source_networks"`
	MediaNetworks  []string           `yaml:"media_networks,omitempty"`
	Lines          []SIPRegistrarLine `yaml:"lines"`
}
type SIPRegistrarLine struct {
	Extension   string   `yaml:"extension"`
	Username    string   `yaml:"username"`
	PasswordEnv string   `yaml:"password_env"`
	Prefixes    []string `yaml:"prefixes,omitempty"`
}

func (c SIPConfig) ValidateRegistrars() error {
	extensions := map[string]bool{}
	accounts := map[string]string{}
	for _, r := range c.Registrars {
		if r.Tenant == "" || !sipTrunkDomain.MatchString(r.Domain) || strings.Contains(r.Domain, "..") || (r.Transport != "udp" && r.Transport != "tcp") || r.Transport == "tcp" && c.TCPListen == "" || len(r.Peers) < 1 || len(r.Peers) > 8 || len(r.ReturnPeers) > 32 || len(r.Lines) < 1 || len(r.SourceNetworks) == 0 {
			return fmt.Errorf("SIP registrar requires a tenant, domain, enabled transport, 1-8 peers, source networks and lines")
		}
		if r.SRVDomain != "" && (!sipTrunkDomain.MatchString(r.SRVDomain) || strings.Contains(r.SRVDomain, "..")) {
			return fmt.Errorf("invalid SIP registrar SRV domain")
		}
		for _, list := range [][]string{r.Peers, r.ReturnPeers} {
			for _, v := range list {
				a, err := netip.ParseAddrPort(v)
				if err != nil || !sipUnicastIPv4(a.Addr()) || a.Port() == 0 || v == c.Listen || v == c.TCPListen {
					return fmt.Errorf("invalid SIP registrar endpoint")
				}
			}
		}
		for _, list := range [][]string{r.SourceNetworks, r.MediaNetworks} {
			for _, v := range list {
				n, err := netip.ParsePrefix(v)
				if err != nil || !n.Addr().Is4() || n.Bits() == 0 || n != n.Masked() {
					return fmt.Errorf("invalid SIP registrar network")
				}
			}
		}
		for _, line := range r.Lines {
			k := r.Tenant + "/" + line.Extension
			if !sipExtension.MatchString(line.Extension) || !sipTrunkUser.MatchString(line.Username) || !sipEnvName.MatchString(line.PasswordEnv) || extensions[k] {
				return fmt.Errorf("invalid or duplicate SIP registrar line")
			}
			extensions[k] = true
			for _, list := range [][]string{r.Peers, r.ReturnPeers} {
				for _, v := range list {
					key := r.Transport + "/" + v + "/" + line.Username
					if owner := accounts[key]; owner != "" && owner != k {
						return fmt.Errorf("ambiguous SIP registrar return route")
					}
					accounts[key] = k
				}
			}
			for _, prefix := range line.Prefixes {
				if !sipDialDigits.MatchString(prefix) {
					return fmt.Errorf("invalid SIP registrar dial prefix")
				}
			}
		}
	}
	return nil
}
