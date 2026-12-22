package sipserver

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pin/tftp/v3"
	"github.com/pion/rtp"
	"github.com/pion/srtp/v3"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/tlsutil"
)

func TestSecureSIPAndTFTPProvisioning(t *testing.T) {
	ctx := t.Context()
	store := newVoiceTestStore(t)
	tenant, err := store.CreateTenant(ctx, "secure-office")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.CreateDomain(ctx, tenant.ID, "secure.test")
	if err != nil {
		t.Fatal(err)
	}
	create := func(name, extension string) (string, string) {
		t.Helper()
		user, err := store.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: name + "@secure.test", LocalPart: name, DisplayName: "Phone " + name, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		password, err := Provision(ctx, store, user, extension)
		if err != nil {
			t.Fatal(err)
		}
		return user.Email, password
	}
	caller, pass := create("caller", "101")
	callee, calleePass := create("callee", "102")
	t.Setenv("TAYGA_TEST_PHONES_SECRET", pass)
	cert, key, roots := testSIPCertificate(t)
	s, err := Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0",
		TLS: &config.SIPTLSConfig{Listen: "127.0.0.1:0", Host: "sip.test", CertFile: cert, KeyFile: key, RequirePhones: true},
		Provisioning: &config.SIPProvisioningConfig{Listen: "127.0.0.1:0", AllowedNetworks: []string{"127.0.0.0/30"}, Devices: []config.SIPProvisioningDevice{
			{MAC: "00:11:22:33:44:55", IP: "127.0.0.1", User: caller, PasswordEnv: "TAYGA_TEST_PHONES_SECRET", Profile: "yealink", Secure: true},
		}},
	}, "sip.test", store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	retrieve := func(local, name string) (string, error) {
		t.Helper()
		client, err := tftp.NewClient(s.provisioning.conn.LocalAddr().String())
		if err != nil {
			t.Fatal(err)
		}
		if err := client.SetLocalAddr(local); err != nil {
			t.Fatal(err)
		}
		client.SetTimeout(time.Second)
		transfer, err := client.Receive(name, "octet")
		if err != nil {
			return "", err
		}
		var data bytes.Buffer
		_, err = transfer.WriteTo(&data)
		return data.String(), err
	}
	profile, err := retrieve("127.0.0.1", "001122334455.cfg")
	if err != nil || !strings.Contains(profile, pass) || !strings.Contains(profile, "transport_type = 2") || !strings.Contains(profile, "srtp_encryption = 2") {
		t.Fatal("secure TFTP profile was not delivered")
	}
	if _, err := retrieve("127.0.0.2", "001122334455.cfg"); err == nil {
		t.Fatal("TFTP profile was disclosed to the wrong IP")
	}
	restricted, err := Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0", Provisioning: &config.SIPProvisioningConfig{
		Listen: "127.0.0.1:0", AllowedNetworks: []string{"127.0.0.2/32"},
	}}, "sip.test", store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restricted.Close)
	outside, err := net.DialUDP("udp4", nil, restricted.provisioning.conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer outside.Close()
	if err := outside.SetDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := outside.Write([]byte("\x00\x01001122334455.cfg\x00octet\x00")); err != nil {
		t.Fatal(err)
	}
	if _, err := outside.Read(make([]byte, 512)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("TFTP responded to a source outside allowed_networks: %v", err)
	}
	book, err := retrieve("127.0.0.1", "phonebook-001122334455.xml")
	if err != nil || !strings.Contains(book, "Phone callee") || strings.Contains(book, pass) {
		t.Fatal("TFTP did not deliver the tenant directory")
	}
	cards, err := retrieve("127.0.0.1", "service-codes-001122334455.vcf")
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"*8", "*43", "*52", "*53", "*65", "*70", "*71", "*72", "*73", "*78", "*79", "*90", "*91", "*97"} {
		if !strings.Contains(book, code) || !strings.Contains(cards, code) || strings.Contains(cards, pass) {
			t.Fatalf("TFTP service code %s is missing or its file contains SIP credentials", code)
		}
	}
	if _, err := retrieve("127.0.0.2", "service-codes-001122334455.vcf"); err == nil {
		t.Fatal("TFTP service codes were disclosed to the wrong IP")
	}
	udp := newPhone(t, s, "101", caller, pass)
	udp.send(udp.start(sip.REGISTER, "sip:"+s.addr.String(), "", nil))
	udp.response(403)
	securePhone := func(number, user, password string) *phone {
		t.Helper()
		p := newPhone(t, s, number, user, password)
		p.server = net.UDPAddrFromAddrPort(s.tlsConn.Addr().(*net.TCPAddr).AddrPort())
		conn, err := tls.Dial("tcp", s.tlsConn.Addr().String(), &tls.Config{ServerName: "sip.test", RootCAs: roots, MinVersion: tls.VersionTLS12})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		p.signaling, p.stream = conn, bufio.NewReader(conn)
		p.authorize(p.start(sip.REGISTER, "sip:"+p.server.String(), "", nil), "SHA-256")
		p.response(200)
		return p
	}
	first, second := securePhone("101", caller, pass), securePhone("102", callee, calleePass)
	checkSecureCall(t, first, second, "TLS")
}
func checkSecureCall(t *testing.T, first, second *phone, protocol string) {
	plain := first.authorize(first.start(sip.INVITE, "sip:102@"+first.server.String(), "", []byte(first.sound())), "SHA-256")
	first.send(first.dialogRequest(sip.ACK, plain, first.response(488), false))
	firstKey := bytes.Repeat([]byte{0x11}, 30)
	secondKey := bytes.Repeat([]byte{0x33}, 30)
	secureAudio := func(p *phone, material []byte, tag string) string {
		return strings.Replace(p.sound(), "RTP/AVP", "RTP/SAVP", 1) + "a=crypto:" + tag + " " + sdesSuite + " inline:" + base64.StdEncoding.EncodeToString(material) + "\r\n"
	}
	callerOffer := first.authorize(first.start(sip.INVITE, "sip:102@"+first.server.String(), "", []byte(secureAudio(first, firstKey, "7"))), "SHA-256")
	calleeOffer := second.request(sip.INVITE)
	if calleeOffer.Via().Transport != protocol || calleeOffer.From().DisplayName != "Phone caller" {
		t.Fatalf("unexpected secure SIP routing / display name: %s %q", calleeOffer.Via().Transport, calleeOffer.From().DisplayName)
	}
	tag, txToSecond := testSDESCrypto(t, calleeOffer.Body())
	second.send(reply(calleeOffer, 200, "OK", "<sip:102@"+second.conn.LocalAddr().String()+";transport="+strings.ToLower(protocol)+">", secureAudio(second, secondKey, tag)))
	second.request(sip.ACK)
	callerAnswer := first.response(200)
	first.send(first.dialogRequest(sip.ACK, callerOffer, callerAnswer, true))
	tag, txToFirst := testSDESCrypto(t, callerAnswer.Body())
	if tag != "7" || bytes.Equal(txToFirst, secondKey) || bytes.Equal(txToSecond, firstKey) || bytes.Equal(txToSecond, txToFirst) {
		t.Fatal("Tayga did not negotiate independent SRTP keys")
	}
	writeRead := func(source, dest *phone, relayAddress *net.UDPAddr, txKey, rxKey []byte, ssrc uint32) {
		t.Helper()
		tx, err := srtp.CreateContext(txKey[:16], txKey[16:], srtp.ProtectionProfileAes128CmHmacSha1_80)
		if err != nil {
			t.Fatal(err)
		}
		rx, err := srtp.CreateContext(rxKey[:16], rxKey[16:], srtp.ProtectionProfileAes128CmHmacSha1_80)
		if err != nil {
			t.Fatal(err)
		}
		packet := rtp.Packet{Header: rtp.Header{Version: 2, SSRC: ssrc, SequenceNumber: 1, PayloadType: 0}, Payload: bytes.Repeat([]byte{0x55}, 160)}
		clear, err := packet.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		cipher, err := tx.EncryptRTP(nil, clear, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := source.rtp.WriteToUDP(clear, relayAddress); err != nil {
			t.Fatal(err)
		}
		if _, err := source.rtp.WriteToUDP(cipher, relayAddress); err != nil {
			t.Fatal(err)
		}
		_ = dest.rtp.SetReadDeadline(time.Now().Add(2 * time.Second))
		buffer := make([]byte, 1500)
		n, _, err := dest.rtp.ReadFromUDP(buffer)
		if err != nil {
			t.Fatal(err)
		}
		decrypted, err := rx.DecryptRTP(nil, buffer[:n], nil)
		if err != nil || !bytes.Equal(decrypted, clear) {
			t.Fatal("relayed audio did not authenticate and decrypt")
		}
	}
	writeRead(first, second, advertisedAudio(t, callerAnswer.Body()), firstKey, txToSecond, 42)
	writeRead(second, first, advertisedAudio(t, calleeOffer.Body()), secondKey, txToFirst, 43)
	first.send(first.dialogRequest(sip.BYE, callerOffer, callerAnswer, true))
	first.response(200)
	second.send(reply(second.request(sip.BYE), 200, "OK", "", ""))
}

func TestManagedSIPCertificateTakesEffectWithoutRestart(t *testing.T) {
	cfg := config.Default()
	cfg.TLS.CertsDir = t.TempDir()
	cfg.TLS.CertFile, cfg.TLS.KeyFile, _ = testSIPCertificate(t)
	cfg.TLS.AutoGenerate = false
	cfg.SIP = config.SIPConfig{Listen: "127.0.0.1:0", TLS: &config.SIPTLSConfig{Listen: "127.0.0.1:0", Host: "sip.test"}}
	manager, err := tlsutil.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	https := manager.Status().Fingerprint
	if https == "" {
		t.Fatal("global TLS certificate not seeded")
	}
	s, err := StartWithCertificates(t.Context(), cfg.SIP, "sip.test", newVoiceTestStore(t), slog.New(slog.NewTextHandler(io.Discard, nil)), manager)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	dialer := &net.Dialer{Timeout: time.Second}
	client := &tls.Config{ServerName: "sip.test", RootCAs: x509.NewCertPool(), MinVersion: tls.VersionTLS12}
	if conn, err := tls.DialWithDialer(dialer, "tcp", s.tlsConn.Addr().String(), client); err == nil {
		conn.Close()
		t.Fatal("SIP TLS accepted an unauthenticated handshake before issuance")
	}
	for i := 0; i < 2; i++ {
		if err := manager.IssueSIPCertificate("sip.test", 30); err != nil {
			t.Fatal(err)
		}
		public, err := manager.SIPCertificatePEM("sip.test")
		if err != nil {
			t.Fatal(err)
		}
		block, rest := pem.Decode(public)
		if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
			t.Fatal("download should contain only the public certificate")
		}
		client.RootCAs = x509.NewCertPool()
		if !client.RootCAs.AppendCertsFromPEM(public) {
			t.Fatal("could not trust issued certificate")
		}
		conn, err := tls.DialWithDialer(dialer, "tcp", s.tlsConn.Addr().String(), client)
		if err != nil {
			t.Fatal(err)
		}
		peer := conn.ConnectionState().PeerCertificates[0]
		conn.Close()
		if !bytes.Equal(peer.Raw, block.Bytes) {
			t.Fatal("SIP listener did not serve the freshly issued certificate")
		}
		reopened, err := tlsutil.NewManager(cfg)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := reopened.SIPCertificatePEM("sip.test")
		if err != nil || !bytes.Equal(stored, public) || reopened.Status().Fingerprint != https || manager.Status().Fingerprint != https {
			t.Fatal("SIP certificate was not persisted independently from the global certificate")
		}
	}
}

func testSIPCertificate(t *testing.T) (string, string, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	info := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"sip.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	cert, err := x509.CreateCertificate(rand.Reader, info, info, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyWire, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
	if err := os.WriteFile(certFile, certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyWire}), 0600); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("could not trust test certificate")
	}
	return certFile, keyFile, roots
}

func testSDESCrypto(t *testing.T, body []byte) (string, []byte) {
	t.Helper()
	for _, line := range strings.Split(string(body), "\r\n") {
		value, ok := strings.CutPrefix(line, "a=crypto:")
		f := strings.Fields(value)
		if ok && len(f) == 3 && f[1] == sdesSuite {
			decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(f[2], "inline:"))
			if err == nil && len(decoded) == 30 {
				return f[0], decoded
			}
		}
	}
	t.Fatal("no SRTP key in SDP")
	return "", nil
}
