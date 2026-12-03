package sipserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/pin/tftp/v3"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

type phoneProvisioning struct {
	server *tftp.Server
	conn   *net.UDPConn
	done   chan struct{}
	dls    openStageProvisioning
}

type provisioningPacketConn struct {
	net.PacketConn
	networks []netip.Prefix
}

func (c provisioningPacketConn) ReadFrom(buf []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.PacketConn.ReadFrom(buf)
		if err != nil {
			return n, addr, err
		}
		if allowedProvisioningIP(c.networks, addr.(*net.UDPAddr).AddrPort().Addr().Unmap()) {
			return n, addr, nil
		}
	}
}

func allowedProvisioningIP(networks []netip.Prefix, ip netip.Addr) bool {
	for _, network := range networks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

type phoneTemplate struct {
	file string
	body string
}

type provisionFile struct {
	device    config.SIPProvisioningDevice
	ip        netip.Addr
	profile   *template.Template
	directory bool
	codesOnly bool
}

type profileValues struct {
	Host, Port, Registrar, Extension, User, Password, Name, MAC string
	VoicemailNumber, PhonebookURL, ProvisioningHost             string
	Secure                                                      bool
}

var provisioningFilename = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`)
var registrarHost = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9.-]{0,251}[a-zA-Z0-9])?$`)

func (s *Server) startProvisioning(cfg config.SIPProvisioningConfig) (*phoneProvisioning, error) {
	listen, err := netip.ParseAddrPort(cfg.Listen)
	if err != nil || !listen.Addr().Is4() || (!listen.Addr().IsPrivate() && !listen.Addr().IsLoopback()) {
		return nil, errors.New("SIP provisioning requires a private IPv4 listener")
	}
	networks, err := cfg.Networks()
	if err != nil {
		return nil, err
	}
	registrar := cfg.Registrar
	if registrar == "" {
		registrar = s.addr.String()
	}
	host, port, err := net.SplitHostPort(registrar)
	portNumber, _ := strconv.ParseUint(port, 10, 16)
	if err != nil || !registrarHost.MatchString(host) || portNumber == 0 {
		return nil, errors.New("SIP provisioning registrar must be host:port")
	}
	files := make(map[string]provisionFile)
	serviceFiles := make(map[string]provisionFile)
	grandstreamBooks := make(map[netip.Addr]provisionFile)
	dls := openStageProvisioning{
		networks: networks,
		devices:  make(map[netip.Addr]config.SIPProvisioningDevice),
		host:     host,
		port:     port,
	}
	macs := make(map[string]bool)
	for _, device := range cfg.Devices {
		hw, macErr := net.ParseMAC(device.MAC)
		ip, ipErr := netip.ParseAddr(device.IP)
		if macErr != nil || len(hw) != 6 || hw[0]&1 != 0 || ipErr != nil || !ip.Is4() ||
			(!ip.IsPrivate() && !ip.IsLoopback()) || device.User == "" || device.PasswordEnv == "" ||
			(device.Secure && s.tlsConn == nil) || (s.requireTLS && !device.Secure) {
			return nil, fmt.Errorf("invalid provisioning device %q", device.MAC)
		}
		if !allowedProvisioningIP(networks, ip) {
			return nil, fmt.Errorf("phone %q is outside sip.provisioning.allowed_networks", device.MAC)
		}
		device.MAC = hex.EncodeToString(hw)
		if macs[device.MAC] {
			return nil, fmt.Errorf("duplicate provisioning MAC %q", device.MAC)
		}
		macs[device.MAC] = true
		codesFile := "service-codes-" + device.MAC + ".vcf"
		serviceFiles[codesFile] = provisionFile{device: device, ip: ip, directory: true, codesOnly: true}
		if device.Profile == "siemens-openstage" {
			if device.Filename != "" || device.TemplateFile != "" {
				return nil, fmt.Errorf("phone %s uses DLS and does not take a filename or template_file", device.MAC)
			}
			if _, found := dls.devices[ip]; found {
				return nil, fmt.Errorf("duplicate OpenStage provisioning IP %s", ip)
			}
			dls.devices[ip] = device
			continue
		}
		entry, ok := phoneTemplates[device.Profile]
		if device.Profile == "custom" {
			data, err := os.ReadFile(device.TemplateFile)
			if err != nil || len(data) == 0 || len(data) > 65536 {
				return nil, fmt.Errorf("invalid template for phone %s", device.MAC)
			}
			entry = phoneTemplate{file: device.Filename, body: string(data)}
			ok = true
		}
		if !ok {
			return nil, fmt.Errorf("unknown phone profile %q", device.Profile)
		}
		if device.Secure && (device.Profile == "audiocodes-400hd" || device.Profile == "snom-d") {
			return nil, fmt.Errorf("secure provisioning for %q requires a firmware-specific custom template", device.Profile)
		}
		name := strings.ReplaceAll(entry.file, "{mac}", device.MAC)
		if device.Filename != "" {
			name = strings.ReplaceAll(device.Filename, "{mac}", device.MAC)
		}
		name = strings.ToLower(name)
		book := "phonebook-" + device.MAC + ".xml"
		if !provisioningFilename.MatchString(name) || name == book {
			return nil, fmt.Errorf("invalid configuration filename for phone %s", device.MAC)
		}
		if _, found := files[name]; found {
			return nil, fmt.Errorf("duplicate provisioning filename %q", name)
		}
		if _, found := files[book]; found {
			return nil, fmt.Errorf("duplicate phonebook filename %q", book)
		}
		tpl, err := parsePhoneTemplate(name, entry.body)
		if err != nil {
			return nil, fmt.Errorf("cannot parse template for phone %s: %w", device.MAC, err)
		}
		files[name] = provisionFile{device: device, ip: ip, profile: tpl}
		files[book] = provisionFile{device: device, ip: ip, directory: true}
		if device.Profile == "grandstream" {
			if _, found := grandstreamBooks[ip]; found {
				// A fixed phonebook.xml request cannot distinguish devices sharing an IP.
				grandstreamBooks[ip] = provisionFile{}
			} else {
				grandstreamBooks[ip] = files[book]
			}
		}
		if device.Profile == "poly-uc" {
			master := device.MAC + ".cfg"
			if master != name {
				if _, found := files[master]; found {
					return nil, fmt.Errorf("duplicate Poly bootstrap filename %q", master)
				}
				bootstrap, err := template.New(master).Parse(xml.Header + `<APPLICATION CONFIG_FILES="` + name + `"/>`)
				if err != nil {
					return nil, err
				}
				files[master] = provisionFile{device: device, ip: ip, profile: bootstrap}
			}
			nativeBook := device.MAC + "-directory.xml"
			for _, alias := range []string{nativeBook, "dir/" + nativeBook} {
				if _, found := files[alias]; found {
					return nil, fmt.Errorf("duplicate Poly directory filename %q", alias)
				}
				files[alias] = files[book]
			}
		}
	}
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(listen))
	if err != nil {
		return nil, err
	}
	provisioning := &phoneProvisioning{conn: conn, done: make(chan struct{}), dls: dls}
	slots := make(chan struct{}, 32)
	provisioning.server = tftp.NewServer(func(filename string, transfer io.ReaderFrom) error {
		sender, valid := transfer.(tftp.OutgoingTransfer)
		if !valid {
			return os.ErrNotExist
		}
		remote := sender.RemoteAddr()
		ip := remote.AddrPort().Addr().Unmap()
		name := strings.ToLower(filename)
		assigned, assignedOK := s.routing.active.Load().provisioning.files[provisioningFileKey{ip, name}]
		item, legacyOK := files[name]
		if !legacyOK || item.ip != ip {
			if name == "phonebook.xml" {
				item, legacyOK = grandstreamBooks[ip]
			} else {
				item, legacyOK = serviceFiles[name]
			}
		}
		if assignedOK {
			item = assigned.file
		} else if !legacyOK || item.ip != ip {
			return os.ErrNotExist
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			return errors.New("provisioning server is busy")
		}
		ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
		var user *storage.User
		var values profileValues
		var err error
		if assignedOK {
			user, values, err = s.provisionAssignedValues(ctx, assigned.phone)
		} else {
			user, values, err = s.provisionValues(ctx, item.device, host, port)
		}
		if err != nil {
			cancel()
			return os.ErrNotExist
		}
		addr := conn.LocalAddr().(*net.UDPAddr).AddrPort()
		tftpHost := addr.String()
		if addr.Port() == 69 {
			tftpHost = addr.Addr().String()
		}
		values.PhonebookURL = "tftp://" + tftpHost + "/phonebook-" + item.device.MAC + ".xml"
		if item.device.Profile == "grandstream" {
			legacyBook := grandstreamBooks[ip].device.MAC == item.device.MAC && (files["phonebook.xml"].ip != ip)
			if assignedOK || legacyBook {
				values.ProvisioningHost = tftpHost
			}
		}
		data, err := s.provisionData(ctx, item, user, values)
		cancel()
		if err != nil {
			return os.ErrNotExist
		}
		sender.SetSize(int64(len(data)))
		_, err = transfer.ReadFrom(bytes.NewReader(data))
		if err == nil && !item.directory {
			s.diagnostics.profileDelivered(user, item.device.MAC, item.device.Profile)
		}
		return err
	}, nil)
	provisioning.server.SetTimeout(time.Second)
	go func() {
		defer close(provisioning.done)
		if err := provisioning.server.Serve(provisioningPacketConn{PacketConn: conn, networks: networks}); err != nil && s.ctx.Err() == nil {
			s.log.Error("phone provisioning stopped", "error", err)
		}
	}()
	s.log.Info("TFTP phone provisioning enabled", "udp", conn.LocalAddr())
	return provisioning, nil
}

func (p *phoneProvisioning) close() {
	_ = p.conn.Close()
	p.server.Shutdown()
	<-p.done
}

func (s *Server) provisionData(ctx context.Context, item provisionFile, user *storage.User, values profileValues) ([]byte, error) {
	if item.directory {
		codes := s.provisionServiceContacts(user.TenantID)
		if item.codesOnly {
			return encodePhonebook("vcard", codes)
		}
		entries, err := s.store.ListSIPExtensions(ctx, user.TenantID)
		if err != nil {
			return nil, err
		}
		return encodePhonebook(provisionPhonebookFormat(item.device.Profile), append(codes, entries...))
	}
	var data bytes.Buffer
	if err := item.profile.Execute(&data, values); err != nil {
		return nil, err
	}
	if data.Len() > 65536 {
		return nil, errors.New("phone configuration too large")
	}
	return data.Bytes(), nil
}

func (s *Server) provisionValues(ctx context.Context, device config.SIPProvisioningDevice, host, port string) (*storage.User, profileValues, error) {
	user, values, err := s.provisionValuesWithSecret(ctx, device, host, port, os.Getenv(device.PasswordEnv))
	if err != nil || s.routing.active.Load().provisioning.domains[user.DomainID] {
		return nil, profileValues{}, os.ErrNotExist
	}
	return user, values, nil
}

func matchesProvisioningPassword(email, secret, digest string) bool {
	if secret == "" || strings.ContainsAny(secret+email, "\r\n\x00") {
		return false
	}
	hash := sha256.Sum256([]byte(email + ":" + realm + ":" + secret))
	return subtle.ConstantTimeCompare([]byte(hex.EncodeToString(hash[:])), []byte(digest)) == 1
}

func (s *Server) provisionValuesWithSecret(ctx context.Context, device config.SIPProvisioningDevice, host, port, secret string) (*storage.User, profileValues, error) {
	user, err := s.store.GetUserByEmail(ctx, device.User)
	if err != nil || user == nil || !user.Enabled || user.AuthSource == "resource" || !storage.ServiceAllowed(ctx, s.store, user, "sip") {
		return nil, profileValues{}, os.ErrNotExist
	}
	line, err := s.store.GetSIPExtension(ctx, user.ID)
	if err != nil || line.TenantID != user.TenantID {
		return nil, profileValues{}, os.ErrNotExist
	}
	if !matchesProvisioningPassword(user.Email, secret, line.DigestSHA256) {
		return nil, profileValues{}, os.ErrNotExist
	}
	if device.Secure {
		host, port = s.tlsHost, strconv.Itoa(s.tlsPort)
	}
	name := cleanPhoneName(user.DisplayName)
	if name == "" {
		name = line.Number
	}
	values := profileValues{Host: host, Port: port, Registrar: net.JoinHostPort(host, port),
		Extension: line.Number, User: user.Email, Password: secret, Name: name, MAC: device.MAC, Secure: device.Secure}
	for _, service := range s.UserServiceCodes(user.TenantID).Services {
		if service.Action == "my_voicemail" {
			values.VoicemailNumber = service.Code
		}
	}
	return user, values, nil
}

func parsePhoneTemplate(name, body string) (*template.Template, error) {
	return template.New(name).Funcs(template.FuncMap{
		"xml": xmlValue,
		"json": func(value string) (string, error) {
			encoded, err := json.Marshal(value)
			return string(encoded), err
		},
	}).Option("missingkey=error").Parse(body)
}

func xmlValue(value string) string {
	var output strings.Builder
	_ = xml.EscapeText(&output, []byte(value))
	return output.String()
}

var phoneTemplates = map[string]phoneTemplate{
	"eltex-vp17": {
		file: "{mac}.json",
		body: `{
  "VoIP": {
    "Accounts": {
      "Account1": {
        "Common": {
          "Enable": true,
          "Name": {{json .Name}},
          "Number": {{json .Extension}}{{if .VoicemailNumber}},
          "VoiceMailNumber": {{json .VoicemailNumber}}{{end}}
        },
        "SIP": {
          "Common": {
            "Transport": "{{if .Secure}}TLS{{else}}UDP{{end}}",
            "AuthUsername": {{json .User}},
            "AuthPassword": {{json .Password}}
          },
          "Proxy": {
            "ProxyList": {
              "Proxy1": {
                "ProxyServer": {{json .Registrar}},
                "RegistrationServer": {{json .Registrar}}
              }
            }
          }
        },
        "RTP": {
          "SRTP": {
            "Enable": {{.Secure}},
            "CryptoSuiteOrder1": "AES_CM_128_HMAC_SHA1_80"
          }
        }
      }
    }
  }{{if .PhonebookURL}},
  "System": {
    "Autoprovision": {
      "PhoneBook": {
        "Remote": {
          "Enable": true,
          "URL": {{json .PhonebookURL}},
          "Mode": "Periodic",
          "Period": 300
        }
      }
    }
  },
  "UserInterface": {
    "PhoneBook": {
      "Remote": {
        "Common": {
          "InputFileFormat": "XML"
        }
      }
    }
  }{{end}}
}
`},
	"yealink": {
		file: "{mac}.cfg",
		body: `#!version:1.0.0.1
account.1.enable = 1
account.1.label = {{.Extension}}
account.1.display_name = {{.Name}}
account.1.user_name = {{.Extension}}
account.1.auth_name = {{.User}}
account.1.password = {{.Password}}
account.1.sip_server.1.address = {{.Host}}
account.1.sip_server.1.port = {{.Port}}
account.1.sip_server.1.transport_type = {{if .Secure}}2{{else}}0{{end}}
account.1.srtp_encryption = {{if .Secure}}2{{else}}0{{end}}
{{if .VoicemailNumber}}voice_mail.number.1 = {{.VoicemailNumber}}
{{end}}`},
	"grandstream": {
		file: "cfg{mac}.xml",
		body: `<?xml version="1.0" encoding="UTF-8"?>
<gs_provision><mac>{{.MAC}}</mac><config>
<P271>1</P271><P47>{{xml .Registrar}}</P47>
<P35>{{xml .Extension}}</P35><P36>{{xml .User}}</P36><P34>{{xml .Password}}</P34><P3>{{xml .Name}}</P3>
<P130>{{if .Secure}}2{{else}}0{{end}}</P130><P183>{{if .Secure}}2{{else}}0{{end}}</P183>
{{if .ProvisioningHost}}<P330>2</P330><P331>{{xml .ProvisioningHost}}</P331><P333>0</P333>{{end}}
</config></gs_provision>
`},
	"cisco-mpp": {
		file: "{mac}.cfg",
		body: `<?xml version="1.0" encoding="UTF-8"?>
<flat-profile>
<Line_Enable_1_>Yes</Line_Enable_1_><Proxy_1_>{{xml .Registrar}}</Proxy_1_><Register_1_>Yes</Register_1_>
<Display_Name_1_>{{xml .Name}}</Display_Name_1_><User_ID_1_>{{xml .Extension}}</User_ID_1_>
<Use_Auth_ID_1_>Yes</Use_Auth_ID_1_><Auth_ID_1_>{{xml .User}}</Auth_ID_1_><Password_1_>{{xml .Password}}</Password_1_>
<SIP_Transport_1_>{{if .Secure}}TLS{{else}}UDP{{end}}</SIP_Transport_1_>
{{if .VoicemailNumber}}<Voice_Mail_Number>{{xml .VoicemailNumber}}</Voice_Mail_Number>{{end}}
{{if .Secure}}<Secure_Call_Serv>Yes</Secure_Call_Serv><Secure_Call_Option_1_>Strict</Secure_Call_Option_1_>{{end}}
</flat-profile>
`},
	"poly-uc": {
		file: "{mac}-reg.cfg",
		body: `<?xml version="1.0" encoding="UTF-8"?>
<polycomConfig><reg reg.1.address="{{xml .Extension}}" reg.1.auth.userId="{{xml .User}}" reg.1.auth.password="{{xml .Password}}" reg.1.label="{{xml .Name}}" reg.1.server.1.address="{{xml .Host}}" reg.1.server.1.port="{{.Port}}" reg.1.server.1.transport="{{if .Secure}}TLS{{else}}UDPOnly{{end}}"/>
{{if .Secure}}<sec sec.srtp.offer="1" sec.srtp.require="1"/>{{end}}
{{if .VoicemailNumber}}<msg msg.mwi.1.callBackMode="contact" msg.mwi.1.callBack="{{xml .VoicemailNumber}}"/>{{end}}</polycomConfig>
`},
	"snom-d": {
		file: "{mac}.xml",
		body: `<?xml version="1.0" encoding="UTF-8"?>
<settings><phone-settings>
<user_active idx="1">on</user_active><user_name idx="1">{{xml .Extension}}</user_name>
<user_realname idx="1">{{xml .Name}}</user_realname><user_host idx="1">{{xml .Registrar}}</user_host>
<user_pname idx="1">{{xml .User}}</user_pname><user_pass idx="1">{{xml .Password}}</user_pass>
</phone-settings></settings>
`},
	"audiocodes-400hd": {
		file: "{mac}.cfg",
		body: `voip/line/0/enabled=1
voip/line/0/id={{.Extension}}
voip/line/0/auth_name={{.User}}
voip/line/0/auth_password={{.Password}}
voip/line/0/description={{.Name}}
voip/signalling/sip/use_proxy=1
voip/signalling/sip/proxy_address={{.Host}}
voip/signalling/sip/proxy_port={{.Port}}
voip/signalling/sip/transport_protocol=UDP
`},
}
