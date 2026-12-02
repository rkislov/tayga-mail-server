package sipserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/migrate"
	"github.com/tayga/tms/internal/storage"
)

type PhoneAssignment struct {
	MAC         string  `json:"mac"`
	IP          string  `json:"ip,omitempty"`
	User        string  `json:"user"`
	Profile     string  `json:"profile"`
	Secure      bool    `json:"secure"`
	OpenVPNURL  string  `json:"openvpn_url,omitempty"`
	Password    *string `json:"password,omitempty"`
	PasswordSet bool    `json:"password_set,omitempty"`
}

type DomainProvisioningPlan struct {
	Revision        int64             `json:"revision"`
	Enabled         bool              `json:"enabled"`
	AllowedNetworks []string          `json:"allowed_networks"`
	Registrar       string            `json:"registrar"`
	Devices         []PhoneAssignment `json:"devices"`
	Models          []string          `json:"models,omitempty"`
	TFTP            bool              `json:"tftp"`
}

type storedDomainProvisioning struct {
	Enabled         bool          `json:"enabled"`
	AllowedNetworks []string      `json:"allowed_networks"`
	Registrar       string        `json:"registrar"`
	Devices         []storedPhone `json:"devices"`
}

type storedPhone struct {
	PhoneAssignment
	UserID string `json:"user_id"`
	Secret []byte `json:"secret,omitempty"`
}

type phoneAssignment struct {
	PhoneAssignment
	scope                routingScope
	userID               string
	config               config.SIPProvisioningDevice
	host, port, password string
	explicitRegistrar    bool
	files                map[string]provisionFile
}

type assignedFile struct {
	phone *phoneAssignment
	file  provisionFile
}

type provisioningFileKey struct {
	ip   netip.Addr
	name string
}

type domainProvisioning struct {
	domains  map[string]bool
	byUser   map[string][]*phoneAssignment
	files    map[provisioningFileKey]assignedFile
	dls      map[netip.Addr]*phoneAssignment
	knownIPs map[netip.Addr]bool
}

func phoneModels() []string {
	models := []string{"siemens-openstage"}
	for name := range phoneTemplates {
		models = append(models, name)
	}
	slices.Sort(models)
	return models
}

func (s *Server) DomainProvisioning(ctx context.Context, tenantID, domainID string) (DomainProvisioningPlan, error) {
	rows, err := s.store.ListSIPRouting(ctx)
	if err != nil {
		return DomainProvisioningPlan{}, err
	}
	for _, row := range rows {
		if row.TenantID == tenantID && row.DomainID == domainID {
			return s.provisioningView(row)
		}
	}
	return DomainProvisioningPlan{}, storage.ErrNotFound
}

func (s *Server) provisioningView(row storage.SIPRoutingRecord) (DomainProvisioningPlan, error) {
	doc, err := s.document(row)
	if err != nil {
		return DomainProvisioningPlan{}, err
	}
	view := DomainProvisioningPlan{Revision: row.Revision, Models: phoneModels(), Devices: []PhoneAssignment{}, TFTP: s.provisioning != nil}
	if plan := doc.Provisioning; plan != nil {
		view.Enabled, view.AllowedNetworks, view.Registrar = plan.Enabled, plan.AllowedNetworks, plan.Registrar
		for _, phone := range plan.Devices {
			item := phone.PhoneAssignment
			item.Password, item.PasswordSet = nil, len(phone.Secret) != 0
			view.Devices = append(view.Devices, item)
		}
	}
	return view, nil
}

func phoneSecretScope(scope routingScope, mac, user string) string {
	return "tayga-sip-phone-v1\x00" + scope.key() + "\x00" + mac + "\x00" + user
}

func (s *Server) PutDomainProvisioning(ctx context.Context, tenantID, domainID string, plan DomainProvisioningPlan) (DomainProvisioningPlan, error) {
	scope := routingScope{tenantID, domainID}
	if scope.domainID == "" || len(plan.Devices) > 1024 {
		return DomainProvisioningPlan{}, fmt.Errorf("%w: invalid provisioning scope or device count", ErrSIPRoutingInvalid)
	}
	userIDs := make([]string, len(plan.Devices))
	for i, phone := range plan.Devices {
		email := strings.ToLower(strings.TrimSpace(phone.User))
		account, err := s.store.GetUserByEmail(ctx, email)
		if err != nil || account.TenantID != tenantID || account.DomainID != domainID || !account.Enabled || account.AuthSource == "resource" {
			return DomainProvisioningPlan{}, fmt.Errorf("%w: phone account must belong to this domain", ErrSIPRoutingInvalid)
		}
		hw, err := net.ParseMAC(phone.MAC)
		if err != nil || len(hw) != 6 || hw[0]&1 != 0 {
			return DomainProvisioningPlan{}, fmt.Errorf("%w: invalid phone MAC address", ErrSIPRoutingInvalid)
		}
		phone.MAC, phone.User = hex.EncodeToString(hw), email
		phone.IP, phone.OpenVPNURL = strings.TrimSpace(phone.IP), strings.TrimSpace(phone.OpenVPNURL)
		if phone.Password != nil {
			line, err := s.store.GetSIPExtension(ctx, account.ID)
			if err != nil || !matchesProvisioningPassword(account.Email, *phone.Password, line.DigestSHA256) {
				return DomainProvisioningPlan{}, fmt.Errorf("%w: SIP password does not match the assigned extension", ErrSIPRoutingInvalid)
			}
		}
		plan.Devices[i] = phone
		userIDs[i] = account.ID
	}
	row, err := s.changeRouting(ctx, scope, plan.Revision, func(row storage.SIPRoutingRecord) (routingDocument, error) {
		doc, err := s.document(row)
		if err != nil {
			return doc, err
		}
		devices := make([]storedPhone, 0, len(plan.Devices))
		for i, phone := range plan.Devices {
			userID := userIDs[i]
			var secret []byte
			if phone.Password != nil {
				secret, err = migrate.SealScopedSecret(s.routing.key, phoneSecretScope(scope, phone.MAC, userID), *phone.Password)
				if err != nil {
					return doc, err
				}
			} else if old := doc.Provisioning; old != nil {
				for _, previous := range old.Devices {
					if previous.MAC == phone.MAC && previous.UserID == userID {
						secret = previous.Secret
						break
					}
				}
			}
			if len(secret) == 0 {
				return doc, fmt.Errorf("%w: provide the SIP password for each new phone", ErrSIPRoutingInvalid)
			}
			phone.Password, phone.PasswordSet = nil, false
			devices = append(devices, storedPhone{PhoneAssignment: phone, UserID: userID, Secret: secret})
		}
		doc.Provisioning = &storedDomainProvisioning{
			Enabled: plan.Enabled, AllowedNetworks: plan.AllowedNetworks, Registrar: strings.TrimSpace(plan.Registrar), Devices: devices,
		}
		return doc, nil
	})
	if err != nil {
		return DomainProvisioningPlan{}, err
	}
	return s.provisioningView(row)
}

func (s *Server) compileDomainProvisioning(out *domainProvisioning, row storage.SIPRoutingRecord, plan *storedDomainProvisioning) error {
	if plan == nil {
		return nil
	}
	if out.domains == nil {
		*out = domainProvisioning{
			domains: make(map[string]bool), byUser: make(map[string][]*phoneAssignment),
			files: make(map[provisioningFileKey]assignedFile), dls: make(map[netip.Addr]*phoneAssignment), knownIPs: make(map[netip.Addr]bool),
		}
	}
	out.domains[row.DomainID] = true
	if !plan.Enabled {
		return nil
	}
	scope := scopeOf(row)
	local := s.routing.bootstrap.Provisioning
	networks, err := (config.SIPProvisioningConfig{AllowedNetworks: plan.AllowedNetworks}).Networks()
	if err != nil {
		return fmt.Errorf("domain %s: %w", row.DomainName, err)
	}
	var listenerNetworks []netip.Prefix
	if local != nil {
		listenerNetworks, err = local.Networks()
		if err != nil {
			return err
		}
	}
	registrar := plan.Registrar
	if registrar == "" && local != nil {
		registrar = local.Registrar
	}
	if registrar == "" {
		registrar = s.addr.String()
	}
	host, port, err := provisioningRegistrar(registrar)
	if err != nil {
		return err
	}
	macs := make(map[string]bool, len(plan.Devices))
	for _, record := range plan.Devices {
		item := record.PhoneAssignment
		if macs[item.MAC] {
			return fmt.Errorf("duplicate phone MAC in domain %s", row.DomainName)
		}
		macs[item.MAC] = true
		tls := s.routing.bootstrap.TLS
		if (item.Secure && tls == nil) || (!item.Secure && tls != nil && tls.RequirePhones) {
			return fmt.Errorf("phone %s has a transport incompatible with server SIP TLS", item.MAC)
		}
		if item.OpenVPNURL != "" {
			link, parseErr := url.Parse(item.OpenVPNURL)
			if item.Profile != "yealink" || len(item.OpenVPNURL) > 511 || parseErr != nil || link.Scheme != "https" ||
				link.Hostname() == "" || link.User != nil || link.Fragment != "" || strings.ContainsAny(item.OpenVPNURL, "\r\n\t ") {
				return fmt.Errorf("phone %s requires a Yealink profile and an HTTPS OpenVPN archive URL", item.MAC)
			}
		}
		password, err := migrate.OpenScopedSecret(s.routing.key, phoneSecretScope(scope, item.MAC, record.UserID), record.Secret)
		if err != nil {
			return fmt.Errorf("cannot decrypt provisioning credentials for phone %s", item.MAC)
		}
		phone := &phoneAssignment{PhoneAssignment: item, scope: scope, userID: record.UserID,
			host: host, port: port, password: password, explicitRegistrar: plan.Registrar != "",
			config: config.SIPProvisioningDevice{MAC: item.MAC, IP: item.IP, User: item.User, Profile: item.Profile, Secure: item.Secure}}
		if item.Profile != "siemens-openstage" {
			if item.Secure && (item.Profile == "audiocodes-400hd" || item.Profile == "snom-d") {
				return fmt.Errorf("secure provisioning is unsupported by this profile")
			}
			phone.files, err = domainPhoneFiles(phone.config)
			if err != nil {
				return err
			}
		}
		out.byUser[record.UserID] = append(out.byUser[record.UserID], phone)
		if item.IP == "" {
			continue
		}
		ip, err := netip.ParseAddr(item.IP)
		if err != nil || !ip.Is4() || (!ip.IsPrivate() && !ip.IsLoopback()) || !allowedProvisioningIP(networks, ip) ||
			(local != nil && !allowedProvisioningIP(listenerNetworks, ip)) {
			return fmt.Errorf("phone %s is outside the permitted provisioning networks", item.MAC)
		}
		if out.knownIPs[ip] || (local != nil && slices.ContainsFunc(local.Devices, func(device config.SIPProvisioningDevice) bool {
			legacyIP, _ := netip.ParseAddr(device.IP)
			return legacyIP == ip
		})) {
			return fmt.Errorf("duplicate provisioning IP %s", ip)
		}
		out.knownIPs[ip] = true
		if item.Profile == "siemens-openstage" {
			out.dls[ip] = phone
		}
		out.files[provisioningFileKey{ip, "service-codes-" + item.MAC + ".vcf"}] = assignedFile{
			phone: phone, file: provisionFile{device: phone.config, directory: true, codesOnly: true},
		}
		for name, file := range phone.files {
			out.files[provisioningFileKey{ip, name}] = assignedFile{phone, file}
		}
	}
	return nil
}

func provisioningRegistrar(registrar string) (string, string, error) {
	host, port, err := net.SplitHostPort(registrar)
	number, _ := strconv.ParseUint(port, 10, 16)
	if err != nil || !registrarHost.MatchString(host) || number == 0 {
		return "", "", fmt.Errorf("SIP provisioning registrar must be host:port")
	}
	return host, port, nil
}

func domainPhoneFiles(device config.SIPProvisioningDevice) (map[string]provisionFile, error) {
	entry, ok := phoneTemplates[device.Profile]
	if !ok {
		return nil, fmt.Errorf("unknown phone profile %q", device.Profile)
	}
	name := strings.ToLower(strings.ReplaceAll(entry.file, "{mac}", device.MAC))
	tpl, err := parsePhoneTemplate(name, entry.body)
	if err != nil {
		return nil, err
	}
	book := provisionFile{device: device, directory: true}
	files := map[string]provisionFile{
		name:                               {device: device, profile: tpl},
		"phonebook-" + device.MAC + ".xml": book,
	}
	if device.Profile == "grandstream" {
		files["phonebook.xml"] = book
	}
	if device.Profile == "poly-uc" {
		master := device.MAC + ".cfg"
		if master != name {
			bootstrap, err := template.New(master).Parse(xml.Header + `<APPLICATION CONFIG_FILES="` + name + `"/>`)
			if err != nil {
				return nil, err
			}
			files[master] = provisionFile{device: device, profile: bootstrap}
		}
		nativeBook := device.MAC + "-directory.xml"
		files[nativeBook], files["dir/"+nativeBook] = book, book
	}
	return files, nil
}

func (s *Server) UserPhoneAssignments(user *storage.User) []PhoneAssignment {
	items := []PhoneAssignment{}
	for _, phone := range s.routing.active.Load().provisioning.byUser[user.ID] {
		if phone.scope == (routingScope{user.TenantID, user.DomainID}) {
			items = append(items, PhoneAssignment{MAC: phone.MAC, Profile: phone.Profile, Secure: phone.Secure})
		}
	}
	return items
}

func (s *Server) UserPhonePackage(ctx context.Context, user *storage.User, mac string) ([]byte, error) {
	for _, phone := range s.routing.active.Load().provisioning.byUser[user.ID] {
		if phone.MAC == mac && phone.scope == (routingScope{user.TenantID, user.DomainID}) {
			return s.phonePackage(ctx, user, phone)
		}
	}
	return nil, storage.ErrNotFound
}

func (s *Server) phonePackage(ctx context.Context, user *storage.User, phone *phoneAssignment) ([]byte, error) {
	_, values, err := s.provisionAssignedValues(ctx, phone)
	if err != nil {
		return nil, storage.ErrNotFound
	}
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	defer archive.Close()
	write := func(name string, data []byte) error {
		file, err := archive.Create(name)
		if err == nil {
			_, err = file.Write(data)
		}
		return err
	}
	message := "Import the model-specific configuration file from the phone's administration interface.\nTreat this archive as a password.\n"
	if phone.Profile == "siemens-openstage" {
		message = "Enter the SIP settings from SIP.txt in the phone's administration interface.\nTreat this archive as a password.\n"
		transport := "UDP"
		if values.Secure {
			transport = "TLS"
		}
		manual := fmt.Sprintf("Registrar: %s\nTransport: %s\nExtension: %s\nAuthentication user: %s\nSIP password: %s\n",
			values.Registrar, transport, values.Extension, values.User, values.Password)
		if values.VoicemailNumber != "" {
			manual += "Voice mail number: " + values.VoicemailNumber + "\n"
		}
		if err := write("SIP.txt", []byte(manual)); err != nil {
			return nil, err
		}
	}
	for name, item := range phone.files {
		if item.directory {
			continue
		}
		data, err := s.provisionData(ctx, item, user, values)
		if err != nil {
			return nil, err
		}
		if phone.OpenVPNURL != "" {
			data = append(data, []byte("\nstatic.network.vpn_enable = 1\nstatic.network.vpn.mode = 1\nstatic.openvpn.url = "+phone.OpenVPNURL+"\n")...)
		}
		if err := write(name, data); err != nil {
			return nil, err
		}
	}
	codes := s.provisionServiceContacts(user.TenantID)
	if len(codes) != 0 {
		contacts, err := encodePhonebook("vcard", codes)
		if err != nil {
			return nil, err
		}
		if err := write("service-codes.vcf", contacts); err != nil {
			return nil, err
		}
		var list strings.Builder
		for _, code := range codes {
			fmt.Fprintf(&list, "%s  %s\n", code.Extension, code.Name)
		}
		if err := write("service-codes.txt", []byte(list.String())); err != nil {
			return nil, err
		}
		message += "See service-codes.txt for the available service codes. Import service-codes.vcf on phones that support vCard.\n"
		if phone.Profile != "siemens-openstage" {
			name := "service-codes.xml"
			format := provisionPhonebookFormat(phone.Profile)
			switch phone.Profile {
			case "yealink":
				format = "yealink-local"
			case "grandstream":
				name = "phonebook.xml"
			case "poly-uc":
				name = phone.MAC + "-directory.xml"
			}
			contacts, err := encodePhonebook(format, codes)
			if err != nil {
				return nil, err
			}
			if err := write(name, contacts); err != nil {
				return nil, err
			}
		}
	}
	if err := write("README.txt", []byte(message)); err != nil {
		return nil, err
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (s *Server) provisionAssignedValues(ctx context.Context, phone *phoneAssignment) (*storage.User, profileValues, error) {
	user, values, err := s.provisionValuesWithSecret(ctx, phone.config, phone.host, phone.port, phone.password)
	if err != nil || user.ID != phone.userID || user.TenantID != phone.scope.tenantID || user.DomainID != phone.scope.domainID {
		return nil, profileValues{}, os.ErrNotExist
	}
	if values.Secure && phone.explicitRegistrar {
		values.Host, values.Port, values.Registrar = phone.host, phone.port, net.JoinHostPort(phone.host, phone.port)
	}
	return user, values, nil
}
