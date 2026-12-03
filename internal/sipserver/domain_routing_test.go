package sipserver

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pin/tftp/v3"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

func requireSIPValue[T any](t *testing.T, value T, err error) T {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestDomainSIPDialplanAndOwnedProvisioning(t *testing.T) {
	ctx := t.Context()
	st := newVoiceTestStore(t)
	tenant, err := st.CreateTenant(ctx, "branches")
	org := requireSIPValue(t, tenant, err)
	east, err := st.CreateDomain(ctx, org.ID, "east.test")
	requireSIPValue(t, east, err)
	west, err := st.CreateDomain(ctx, org.ID, "west.test")
	requireSIPValue(t, west, err)
	makeUser := func(domain *storage.Domain, local, extension string) (*storage.User, string) {
		user, err := st.CreateUser(ctx, &storage.User{
			TenantID: org.ID, DomainID: domain.ID, Email: local + "@" + domain.Name, LocalPart: local, Enabled: true,
		})
		requireSIPValue(t, user, err)
		password, err := Provision(ctx, st, user, extension)
		return user, requireSIPValue(t, password, err)
	}
	owner, password := makeUser(east, "owner", "101")
	sameDomain, _ := makeUser(east, "other", "102")
	otherDomain, _ := makeUser(west, "other", "103")
	cfg := config.SIPConfig{Listen: "127.0.0.1:0", Provisioning: &config.SIPProvisioningConfig{
		Listen: "127.0.0.1:0", AllowedNetworks: []string{"127.0.0.0/29"},
	}}
	s, err := Start(ctx, cfg, "sip.test", st, slog.New(slog.NewTextHandler(io.Discard, nil)), make([]byte, 32))
	requireSIPValue(t, s, err)
	t.Cleanup(s.Close)
	eastPhone, err := st.GetSIPExtension(ctx, owner.ID)
	requireSIPValue(t, eastPhone, err)
	westPhone, err := st.GetSIPExtension(ctx, otherDomain.ID)
	requireSIPValue(t, westPhone, err)

	orgPeer := newPhone(t, s, "+74955551100", "", "")
	domainPeer := newPhone(t, s, "+74955551101", "", "")
	const dialed = "+74951230000"
	makePlan := func(peer *phone, callerID, inbound string) RoutingPlan {
		return RoutingPlan{Trunks: []RoutingTrunk{{SIPTrunkConfig: config.SIPTrunkConfig{
			Name: "city", Peer: peer.conn.LocalAddr().String(), MediaPorts: [2]uint16{18000, 18009},
			CallerID: callerID, Inbound: map[string]string{callerID: inbound},
		}}}, Dialplan: []config.SIPDialRule{{Trunk: "city", Prefix: "+7495", Extensions: []string{"101", "103"}}}}
	}
	base, err := s.PutRouting(ctx, org.ID, makePlan(orgPeer, "+74951231100", "103"))
	requireSIPValue(t, base, err)

	binding, err := s.PutDomainProvisioning(ctx, org.ID, east.ID, DomainProvisioningPlan{
		Enabled: true, Registrar: "sip.east.test:5060", AllowedNetworks: []string{"127.0.0.0/30"},
		Devices: []PhoneAssignment{{MAC: "02:00:00:00:00:01", IP: "127.0.0.1", User: owner.Email, Profile: "yealink",
			Password: &password, OpenVPNURL: "https://vpn.east.test/phone.tar"}},
	})
	requireSIPValue(t, binding, err)
	if len(binding.Devices) != 1 || !binding.Devices[0].PasswordSet || binding.Devices[0].Password != nil {
		t.Fatalf("assignment secret was not masked: %+v", binding)
	}
	if inherited := s.routing.active.Load().dialTrunk(eastPhone, dialed); inherited.trunk == nil || inherited.trunk.domainID != "" {
		t.Fatal("provisioning alone changed the domain's dial plan")
	}

	plan := makePlan(domainPeer, "+74951231101", westPhone.Number)
	plan.Revision = binding.Revision
	domainPlan, err := s.PutDomainRouting(ctx, org.ID, east.ID, plan)
	requireSIPValue(t, domainPlan, err)
	if got := s.routing.active.Load().dialTrunk(eastPhone, dialed); got.trunk == nil || got.trunk.domainID != east.ID {
		t.Fatal("east domain did not use its own plan")
	}
	if got := s.routing.active.Load().dialTrunk(westPhone, dialed); got.trunk == nil || got.trunk.domainID != "" {
		t.Fatal("west domain was affected by east domain routing")
	}

	// A carrier assigned to east may not reach a phone belonging to west.
	invite := domainPeer.start(sip.INVITE, "sip:+74951231101@"+s.addr.String(), "", []byte(domainPeer.sound()))
	domainPeer.send(invite)
	domainPeer.send(domainPeer.dialogRequest(sip.ACK, invite, domainPeer.response(404), false))
	deadline := time.Now().Add(2 * time.Second)
	for {
		logged, err := st.ListSIPCallLog(ctx, storage.SIPCallLogFilter{
			TenantID: org.ID, DomainID: east.ID, SinceMS: 1, UntilMS: time.Now().UnixMilli() + 1000, Limit: 5,
			Query: invite.CallID().Value(),
		})
		requireSIPValue(t, logged, err)
		if len(logged) == 1 && strings.Contains(logged[0], "destination_unknown") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("denied domain INVITE was not logged: %v", logged)
		}
		time.Sleep(10 * time.Millisecond)
	}

	const mac = "020000000001"
	for _, user := range []*storage.User{sameDomain, otherDomain} {
		if _, err := s.UserPhonePackage(ctx, user, mac); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("another user obtained an assigned phone: %v", err)
		}
	}
	archive, err := s.UserPhonePackage(ctx, owner, mac)
	requireSIPValue(t, archive, err)
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	requireSIPValue(t, reader, err)
	profile, err := reader.Open(mac + ".cfg")
	requireSIPValue(t, profile, err)
	data, err := io.ReadAll(profile)
	profile.Close()
	requireSIPValue(t, data, err)
	if !bytes.Contains(data, []byte(password)) || !bytes.Contains(data, []byte("static.openvpn.url = https://vpn.east.test/phone.tar")) {
		t.Fatal("downloaded profile lacks the assigned SIP and OpenVPN settings")
	}
	for _, filename := range []string{"service-codes.vcf", "service-codes.txt", "service-codes.xml"} {
		file, err := reader.Open(filename)
		requireSIPValue(t, file, err)
		content, err := io.ReadAll(file)
		file.Close()
		requireSIPValue(t, content, err)
		for _, code := range []string{"*8", "*43", "*52", "*53", "*65", "*70", "*71", "*72", "*73", "*78", "*79", "*90", "*91", "*97"} {
			if !bytes.Contains(content, []byte(code)) || bytes.Contains(content, []byte(password)) {
				t.Fatalf("%s is missing %s or contains configuration credentials", filename, code)
			}
		}
	}
	client, err := tftp.NewClient(s.provisioning.conn.LocalAddr().String())
	requireSIPValue(t, client, err)
	client.SetTimeout(time.Second)
	transfer, err := client.Receive(mac+".cfg", "octet")
	requireSIPValue(t, transfer, err)
	var local bytes.Buffer
	_, err = transfer.WriteTo(&local)
	if err != nil || !bytes.Contains(local.Bytes(), []byte(password)) || bytes.Contains(local.Bytes(), []byte("openvpn.url")) {
		t.Fatal("TFTP should return the local profile without the remote VPN URL")
	}
	view, err := s.DomainProvisioning(ctx, org.ID, east.ID)
	requireSIPValue(t, view, err)
	if view.Revision != domainPlan.Revision || len(view.Devices) != 1 {
		t.Fatal("a domain dial-plan update lost the phone assignment")
	}
}

func TestSIPAdmissionEnforcesACLAndBurst(t *testing.T) {
	gate, err := newAdmission(config.SIPSecurityConfig{
		AllowedNetworks: []string{"192.0.2.0/24"}, RequestsPerIP: 1, RequestsTotal: 10,
	})
	requireSIPValue(t, gate, err)
	allowed := netip.MustParseAddr("192.0.2.5")
	foreign := netip.MustParseAddr("198.51.100.5")
	now := time.Now()
	if gate.allow(now, foreign, false) || !gate.allow(now, foreign, true) ||
		!gate.allow(now, allowed, false) || !gate.allow(now, allowed, false) || gate.allow(now, allowed, false) {
		t.Fatal("SIP admission did not enforce the CIDR or initial burst")
	}
	if !gate.allow(now.Add(time.Second), allowed, false) {
		t.Fatal("SIP admission did not replenish the per-IP budget")
	}
}
