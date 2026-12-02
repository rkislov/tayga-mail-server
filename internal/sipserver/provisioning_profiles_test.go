package sipserver

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pin/tftp/v3"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

func TestEltexAndOpenStageProvisioning(t *testing.T) {
	ctx := t.Context()
	store := newVoiceTestStore(t)
	tenant, err := store.CreateTenant(ctx, "desk-phones")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.CreateDomain(ctx, tenant.ID, "phones.test")
	if err != nil {
		t.Fatal(err)
	}
	name := `Телефон "А" & Б`
	const phoneName = "Телефон А & Б"
	user, err := store.CreateUser(ctx, &storage.User{
		TenantID: tenant.ID, DomainID: domain.ID, Email: "operator@phones.test", LocalPart: "operator", DisplayName: name, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	password, err := Provision(ctx, store, user, "101")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAYGA_TEST_DESK_PHONE_PASSWORD", password)
	cert, key, _ := testSIPCertificate(t)
	cfg := config.SIPConfig{
		Listen: "127.0.0.1:0",
		TLS:    &config.SIPTLSConfig{Listen: "127.0.0.1:0", Host: "sip.test", CertFile: cert, KeyFile: key},
		Provisioning: &config.SIPProvisioningConfig{
			Listen: "127.0.0.1:0", Registrar: "phones.test:5060",
			Devices: []config.SIPProvisioningDevice{
				{MAC: "00:11:22:33:44:55", IP: "127.0.0.1", User: user.Email, PasswordEnv: "TAYGA_TEST_DESK_PHONE_PASSWORD", Profile: "eltex-vp17", Secure: true},
				{MAC: "00:11:22:33:44:56", IP: "127.0.0.2", User: user.Email, PasswordEnv: "TAYGA_TEST_DESK_PHONE_PASSWORD", Profile: "siemens-openstage", Secure: true},
			},
		},
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, invalid := range [][]string{nil, {"127.0.0.1"}, {"0.0.0.0/0"}, {"::1/128"}, {"127.0.0.1/32"}} {
		cfg.Provisioning.AllowedNetworks = invalid
		server, err := Start(ctx, cfg, "sip.test", store, log)
		if err == nil {
			server.Close()
			t.Fatalf("unexpectedly accepted TFTP allowlist %v", invalid)
		}
	}
	cfg.Provisioning.AllowedNetworks = []string{"127.0.0.0/30"}
	server, err := Start(ctx, cfg, "sip.test", store, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	client, err := tftp.NewClient(server.provisioning.conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	client.SetTimeout(time.Second)
	transfer, err := client.Receive("001122334455.JSON", "octet")
	if err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	if _, err := transfer.WriteTo(&data); err != nil {
		t.Fatal(err)
	}
	var profile struct {
		System struct {
			Autoprovision struct {
				PhoneBook struct {
					Remote struct {
						Enable bool
						URL    string
					}
				}
			}
		}
		VoIP struct {
			Accounts struct {
				Account1 struct {
					Common struct {
						Enable                        bool
						Name, Number, VoiceMailNumber string
					}
					SIP struct {
						Common struct{ Transport, AuthUsername, AuthPassword string }
						Proxy  struct {
							ProxyList struct {
								Proxy1 struct{ ProxyServer, RegistrationServer string }
							}
						}
					}
					RTP struct {
						SRTP struct {
							Enable            bool
							CryptoSuiteOrder1 string
						}
					}
				}
			}
		}
	}
	if err := json.Unmarshal(data.Bytes(), &profile); err != nil {
		t.Fatal(err)
	}
	line := profile.VoIP.Accounts.Account1
	registrar := net.JoinHostPort("sip.test", strconv.Itoa(server.tlsPort))
	if !line.Common.Enable || line.Common.Number != "101" || line.Common.Name != phoneName || line.Common.VoiceMailNumber != "*97" ||
		line.SIP.Common.Transport != "TLS" || line.SIP.Common.AuthUsername != user.Email || line.SIP.Common.AuthPassword != password ||
		line.SIP.Proxy.ProxyList.Proxy1.ProxyServer != registrar || line.SIP.Proxy.ProxyList.Proxy1.RegistrationServer != registrar ||
		!line.RTP.SRTP.Enable || line.RTP.SRTP.CryptoSuiteOrder1 != sdesSuite {
		t.Fatal("Eltex JSON has incorrect SIP settings")
	}

	directory := profile.System.Autoprovision.PhoneBook.Remote
	if !directory.Enable || directory.URL != "tftp://"+server.provisioning.conn.LocalAddr().String()+"/phonebook-001122334455.xml" {
		t.Fatalf("Eltex does not fetch the provisioned phonebook: %+v", directory)
	}

	request := func(scheme, source, reason, items string) *httptest.ResponseRecorder {
		t.Helper()
		xml := `<WorkpointMessage xmlns="http://www.siemens.com/DLS"><Message nonce="ABC123"><ReasonForContact>` + reason +
			`</ReasonForContact><ItemList>` + items + `</ItemList></Message></WorkpointMessage>`
		r := httptest.NewRequest(http.MethodPost, scheme+"://phones.test/provisioningService", strings.NewReader(xml))
		r.RemoteAddr = source + ":12345"
		r.Header.Set("X-Forwarded-For", "127.0.0.2")
		w := httptest.NewRecorder()
		server.ServeOpenStageProvisioning(w, r)
		return w
	}
	items := `<Item name="mac-addr">00:11:22:33:44:56</Item>`
	for _, w := range []*httptest.ResponseRecorder{
		request("http", "127.0.0.2", "start-up", items),
		request("https", "127.0.0.1", "start-up", items),
		request("https", "127.0.0.4", "start-up", items),
		request("https", "127.0.0.2", "start-up", `<Item name="mac-addr">00:11:22:33:44:55</Item>`),
	} {
		if w.Code != http.StatusNotFound || bytes.Contains(w.Body.Bytes(), []byte(password)) {
			t.Fatalf("DLS granted unauthorized access: %d", w.Code)
		}
	}
	w := request("https", "127.0.0.2", "start-up", items)
	var response dlsResponse
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || xml.Unmarshal(w.Body.Bytes(), &response) != nil ||
		response.Message.Action != "WriteItems" || response.Message.Nonce != "ABC123" {
		t.Fatalf("invalid DLS provisioning response: %d", w.Code)
	}
	values := make(map[string]string)
	for _, item := range response.Message.Items {
		values[item.Name] = item.Value
	}
	if values["e164"] != "101" || values["sip-name"] != phoneName || values["sip-user-id"] != user.Email || values["sip-pwd"] != password ||
		values["registrar-addr"] != "sip.test" || values["sip-transport-user"] != "2" || values["voip-server-validation"] != "true" ||
		values["voip-payload-security-allowed"] != "true" || values["srtp-key-negotiation-method"] != "1" {
		t.Fatal("OpenStage DLS did not set the expected TLS and SRTP settings")
	}
	w = request("https", "127.0.0.2", "reply-to", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<Action>CleanUp</Action>") || bytes.Contains(w.Body.Bytes(), []byte(password)) {
		t.Fatal("DLS did not end the interaction after the phone acknowledged the configuration")
	}
	for deadline := time.Now().Add(time.Second); ; {
		report, err := server.Diagnostics(ctx, tenant.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Phones) != 1 {
			t.Fatalf("expected one provisioned extension in diagnostics: %+v", report.Phones)
		}
		if profiles := report.Phones[0].Profiles; len(profiles) == 2 && profiles[0].Profile == "eltex-vp17" && profiles[1].Profile == "siemens-openstage" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("TFTP and DLS deliveries did not appear in diagnostics")
		}
		time.Sleep(time.Millisecond)
	}
}
