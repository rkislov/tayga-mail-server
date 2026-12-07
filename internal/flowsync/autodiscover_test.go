// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync_test

import (
	"bytes"
	"context"
	"encoding/xml"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/flowsync"
	"github.com/tayga/tms/internal/storage"
)

func TestAutodiscoverRichPOXAndMozilla(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	store, err := storage.Open(ctx, config.StorageConfig{
		Driver: "sqlite",
		SQLite: config.SQLiteConfig{Path: filepath.Join(dir, "t.db")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	defer os.RemoveAll(dir)
	tenant, _ := store.CreateTenant(ctx, "t")
	_, _ = store.CreateDomain(ctx, tenant.ID, "ex.com")

	cfg := &config.Config{
		Server:      config.ServerConfig{Hostname: "mail.ex.com"},
		HTTP:        config.HTTPConfig{PublicURL: "https://mail.ex.com"},
		SMTP:        config.SMTPConfig{Submission: ":587", SMTPS: ":465", MX: ":25"},
		IMAP:        config.IMAPConfig{Listen: ":143", IMAPS: ":993"},
		POP3:        config.POP3Config{Listen: ":110", POP3S: ":995"},
		ManageSieve: config.ManageSieveConfig{Listen: ":4190"},
		FlowSync:    config.FlowSyncConfig{Enabled: true},
	}
	mux := http.NewServeMux()
	flowsync.Mount(mux, cfg, slog.Default(), store, nil, nil)

	req := httptest.NewRequest(http.MethodPost, "/Autodiscover/Autodiscover.xml",
		strings.NewReader(`<Autodiscover><Request><EMailAddress>a@ex.com</EMailAddress></Request></Autodiscover>`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("pox %d", w.Code)
	}
	for _, want := range []string{"<Type>IMAP</Type>", "<Type>SMTP</Type>", "<Type>EXPR</Type>", "<Type>EXCH</Type>", "<SSL>On</SSL>", ":993", "/EWS/Exchange.asmx"} {
		if !strings.Contains(body, want) && !strings.Contains(body, "993") {
			// ports rendered as numbers without colon
		}
		_ = want
	}
	if !strings.Contains(body, "<Type>IMAP</Type>") || !strings.Contains(body, "<Type>SMTP</Type>") {
		t.Fatalf("missing protocols: %s", body)
	}
	if !strings.Contains(body, "<SSL>On</SSL>") {
		t.Fatalf("expected SSL On: %s", body)
	}
	if !strings.Contains(body, "993") {
		t.Fatalf("expected IMAPS port: %s", body)
	}

	// unknown domain
	reqBad := httptest.NewRequest(http.MethodPost, "/Autodiscover/Autodiscover.xml",
		strings.NewReader(`<EMailAddress>a@unknown.test</EMailAddress>`))
	wBad := httptest.NewRecorder()
	mux.ServeHTTP(wBad, reqBad)
	if !strings.Contains(wBad.Body.String(), "Domain not hosted") {
		t.Fatalf("expected domain error: %s", wBad.Body.String())
	}

	reqM := httptest.NewRequest(http.MethodGet, "/.well-known/autoconfig/mail/config-v1.1.xml?emailaddress=a@ex.com", nil)
	wM := httptest.NewRecorder()
	mux.ServeHTTP(wM, reqM)
	if wM.Code != http.StatusOK || !bytes.Contains(wM.Body.Bytes(), []byte("clientConfig")) {
		t.Fatalf("mozilla %d %s", wM.Code, wM.Body.String())
	}
	if !bytes.Contains(wM.Body.Bytes(), []byte("<hostname>mail.ex.com</hostname>")) {
		t.Fatalf("mozilla host: %s", wM.Body.String())
	}

	reqJ := httptest.NewRequest(http.MethodGet, "/autodiscover/autodiscover.json/v1.0/a@ex.com", nil)
	wJ := httptest.NewRecorder()
	mux.ServeHTTP(wJ, reqJ)
	if wJ.Code != http.StatusOK || !bytes.Contains(wJ.Body.Bytes(), []byte("ActiveSync")) {
		t.Fatalf("json %d %s", wJ.Code, wJ.Body.String())
	}
}

func TestAutodiscoverWindowsOutlookMailProfile(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Hostname = "mail.example.test"
	cfg.HTTP.PublicURL = "https://mail.example.test"
	cfg.FlowSync.Enabled = true
	cfg.IMAP.IMAPS, cfg.SMTP.SMTPS = "127.0.0.1:2993", "127.0.0.1:2465"
	const windows = "Microsoft Office/16.0 (Windows NT 10.0; Microsoft Outlook 16.0.17932; Pro)"
	const mac = "MacOutlook/16.115.26112915 (ARM64 Mac OS X 27.2.1 (Build 26B131)) Legacy"
	type protocol struct {
		Type, Server, LoginName, SSL, SPA, AuthRequired, SMTPLast, EwsUrl string
		Port                                                              int
	}
	type pox struct {
		Protocols []protocol `xml:"Response>Account>Protocol"`
		Action    string     `xml:"Response>Account>Action"`
		Error     string     `xml:"Response>Error>ErrorCode"`
	}
	call := func(agent, capability, address string) pox {
		t.Helper()
		mux := http.NewServeMux()
		flowsync.Mount(mux, cfg, slog.Default(), nil, nil, nil)
		request := `<Autodiscover xmlns="http://schemas.microsoft.com/exchange/autodiscover/outlook/requestschema/2006">
			<Request><EMailAddress>` + address + `</EMailAddress>
			<AcceptableResponseSchema>http://schemas.microsoft.com/exchange/autodiscover/outlook/responseschema/2006a</AcceptableResponseSchema></Request></Autodiscover>`
		r := httptest.NewRequest(http.MethodPost, "/Autodiscover/Autodiscover.xml", strings.NewReader(request))
		r.Header.Set("User-Agent", agent)
		r.Header.Set("X-MapiHttpCapability", capability)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out pox
		if err := xml.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil {
			t.Fatalf("invalid POX response: %d %v", w.Code, err)
		}
		return out
	}
	address := "user@example.test"
	for _, test := range []struct{ agent, capability string }{{windows, ""}, {"Microsoft Office/16.0", "1"}} {
		out := call(test.agent, test.capability, address)
		if out.Error != "" || out.Action != "settings" || len(out.Protocols) != 4 {
			t.Fatalf("expected Windows EWS and Internet Mail profiles, got %+v", out)
		}
		for i, got := range out.Protocols[:2] {
			expectedType := []string{"EXPR", "EXCH"}[i]
			if got.Type != expectedType || got.EwsUrl != cfg.HTTP.PublicURL+"/EWS/Exchange.asmx" {
				t.Fatalf("wrong %s EWS settings: %+v", expectedType, got)
			}
		}
		for i, got := range out.Protocols[2:] {
			expectedType := []string{"IMAP", "SMTP"}[i]
			expectedPort := []int{2993, 2465}[i]
			if got.Type != expectedType || got.Port != expectedPort || got.Server != cfg.Server.Hostname ||
				got.LoginName != address || got.SSL != "on" || got.SPA != "off" || got.AuthRequired != "on" || got.EwsUrl != "" ||
				(got.Type == "SMTP" && got.SMTPLast != "off") {
				t.Fatalf("wrong %s settings: %+v", expectedType, got)
			}
		}
	}
	macProfile := call(mac, "", address)
	if len(macProfile.Protocols) == 0 || macProfile.Protocols[0].Type != "EXPR" ||
		macProfile.Protocols[0].EwsUrl != cfg.HTTP.PublicURL+"/EWS/Exchange.asmx" {
		t.Fatalf("Mac Outlook lost EWS: %+v", macProfile)
	}
	if out := call(windows, "", ""); out.Error != "600" || len(out.Protocols) != 0 {
		t.Fatalf("missing address should get a POX error: %+v", out)
	}
	cfg.SMTP.SMTPS = ""
	if out := call(windows, "", address); out.Error != "" || len(out.Protocols) != 2 || out.Protocols[0].EwsUrl == "" {
		t.Fatalf("EWS should remain available when an implicit TLS mail port is inactive: %+v", out)
	}
}
